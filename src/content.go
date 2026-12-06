package main

import (
	"context"
	"embed"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

//go:embed *.dll
var bundled embed.FS
var digits = regexp.MustCompile(`^\d+$`)
var luaAdd = regexp.MustCompile(`(?im)^\s*addappid\s*\(\s*(\d+)\s*(?:,\s*0\s*,\s*["']([a-fA-F0-9]{64})["'])?\s*\)\s*;?\s*(?:--[^\r\n]*)?$`)
var luaPins = regexp.MustCompile(`(?i)setmanifestid\s*\(\s*(\d+)\s*,\s*["']?(\d+)`)
var installedPins = regexp.MustCompile(`"(\d+)"\s*\{\s*"manifest"\s*"(\d+)"`)

type VDF map[string]any
type Game struct{ ID, Name, Library string }

func parseVDF(text string) (VDF, error) {
	tokens := []string{}
	braces := []bool{}
	for i := 0; i < len(text); {
		switch {
		case text[i] == '/' && i+1 < len(text) && text[i+1] == '/':
			for i < len(text) && text[i] != '\n' {
				i++
			}
		case text[i] == '{' || text[i] == '}':
			tokens = append(tokens, string(text[i]))
			braces = append(braces, true)
			i++
		case text[i] == '"':
			i++
			var b strings.Builder
			closed := false
			for i < len(text) {
				if text[i] == '"' {
					i++
					closed = true
					break
				}
				if text[i] == '\\' && i+1 < len(text) && (text[i+1] == '\\' || text[i+1] == '"') {
					i++
				}
				b.WriteByte(text[i])
				i++
			}
			if !closed {
				return nil, errors.New("Unterminated VDF string")
			}
			tokens = append(tokens, b.String())
			braces = append(braces, false)
		default:
			i++
		}
	}
	pos := 0
	var object func(bool) (VDF, error)
	object = func(nested bool) (VDF, error) {
		m := VDF{}
		for pos < len(tokens) {
			if braces[pos] && tokens[pos] == "}" {
				pos++
				if !nested {
					return nil, errors.New("Unexpected VDF closing brace")
				}
				return m, nil
			}
			if braces[pos] {
				return nil, errors.New("Invalid VDF key")
			}
			key := tokens[pos]
			pos++
			if pos >= len(tokens) {
				return nil, errors.New("Missing VDF value")
			}
			if braces[pos] && tokens[pos] == "{" {
				pos++
				child, err := object(true)
				if err != nil {
					return nil, err
				}
				m[key] = child
			} else {
				if braces[pos] {
					return nil, errors.New("Invalid VDF value")
				}
				m[key] = tokens[pos]
				pos++
			}
		}
		if nested {
			return nil, errors.New("Incomplete VDF")
		}
		return m, nil
	}
	return object(false)
}
func child(m VDF, key string) VDF    { v, _ := m[key].(VDF); return v }
func value(m VDF, key string) string { v, _ := m[key].(string); return v }
func readGames(root string) ([]Game, error) {
	b, err := os.ReadFile(filepath.Join(root, "steamapps", "libraryfolders.vdf"))
	if err != nil {
		return nil, err
	}
	doc, err := parseVDF(string(b))
	if err != nil {
		return nil, err
	}
	libs := child(doc, "libraryfolders")
	if len(libs) == 0 {
		return nil, errors.New("Steam library list is empty")
	}
	games := map[string]Game{}
	for _, entry := range libs {
		lib, ok := entry.(VDF)
		if !ok {
			continue
		}
		path := value(lib, "path")
		if path == "" {
			continue
		}
		for id := range child(lib, "apps") {
			if !digits.MatchString(id) {
				continue
			}
			g := Game{id, "App " + id, path}
			if acf, err := os.ReadFile(filepath.Join(path, "steamapps", "appmanifest_"+id+".acf")); err == nil {
				if d, err := parseVDF(string(acf)); err == nil {
					if name := value(child(d, "AppState"), "name"); name != "" {
						g.Name = name
					}
				}
			}
			games[id] = g
		}
	}
	list := []Game{}
	for _, g := range games {
		list = append(list, g)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].ID < list[j].ID })
	return list, nil
}
func sanitizeLua(raw string) (string, error) {
	lines := []string{"-- Prepared by NextAcc. Manifest pins are intentionally omitted."}
	matches := luaAdd.FindAllStringSubmatch(raw, -1)
	keys := 0
	seen := map[string]bool{}
	for _, m := range matches {
		if seen[m[1]] && m[2] == "" {
			continue
		}
		seen[m[1]] = true
		if m[2] != "" {
			keys++
			lines = append(lines, fmt.Sprintf("addappid(%s,0,%q)", m[1], m[2]))
		} else {
			lines = append(lines, "addappid("+m[1]+")")
		}
	}
	if keys == 0 {
		return "", errors.New("No depot key in LUA")
	}
	return strings.Join(lines, "\n") + "\n", nil
}
func validLua(raw, id string) bool {
	if !regexp.MustCompile(`(?i)addappid\s*\(\s*` + regexp.QuoteMeta(id) + `\s*[,)]`).MatchString(raw) {
		return false
	}
	_, err := sanitizeLua(raw)
	return err == nil
}
func validManifest(b []byte) bool {
	return len(b) >= 12 && binary.LittleEndian.Uint32(b[:4]) == 0x71F617D0 && binary.LittleEndian.Uint32(b[len(b)-4:]) == 0x32C415AB
}

type Downloader struct {
	HTTP     *http.Client
	Home     string
	Progress func(string)
	Skipped  int
	Problems []string
	store    map[string]storeEntry
}
type storeEntry struct {
	Free    bool      `json:"free"`
	Checked time.Time `json:"checked"`
}

func NewDownloader(home string, progress func(string)) *Downloader {
	d := &Downloader{HTTP: &http.Client{Timeout: 20 * time.Second}, Home: home, Progress: progress, store: map[string]storeEntry{}}
	b, _ := os.ReadFile(filepath.Join(home, "data", "store.json"))
	_ = json.Unmarshal(b, &d.store)
	return d
}
func (d *Downloader) get(ctx context.Context, url string, limit int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "NextAcc/3.0")
	resp, err := d.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if int64(len(b)) > limit {
		return nil, errors.New("Download exceeded size bound")
	}
	return b, err
}

// errStoreUnlisted: the store answered but has no page for the app (delisted titles, test and
// beta apps). Such apps are skipped without a report.
var errStoreUnlisted = errors.New("Store free/paid status unavailable")

func (d *Downloader) isFree(ctx context.Context, id string) (bool, error) {
	// Explicit requested exclusions do not depend on store availability.
	if id == "730" || id == "570" || id == "578080" || id == "228980" {
		return true, nil
	}
	if v, ok := d.store[id]; ok && time.Since(v.Checked) < 24*time.Hour {
		return v.Free, nil
	}
	b, err := d.get(ctx, "https://store.steampowered.com/api/appdetails?appids="+id+"&filters=basic", 2<<20)
	if err != nil {
		if cached, ok := d.store[id]; ok {
			return cached.Free, nil
		}
		return false, err
	}
	var response map[string]struct {
		Success bool `json:"success"`
		Data    struct {
			Free *bool `json:"is_free"`
		} `json:"data"`
	}
	if err = json.Unmarshal(b, &response); err != nil {
		return false, err
	}
	v, ok := response[id]
	if !ok || !v.Success || v.Data.Free == nil {
		return false, errStoreUnlisted
	}
	d.store[id] = storeEntry{*v.Data.Free, time.Now().UTC()}
	_ = atomicJSON(filepath.Join(d.Home, "data", "store.json"), d.store)
	return *v.Data.Free, nil
}
func (d *Downloader) Prepare(ctx context.Context, games []Game) ([]Plan, error) {
	plans := []Plan{}
	seen := map[string]bool{}
	for index, g := range games {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		d.Progress(fmt.Sprintf("Oyun verileri hazırlanıyor: %d / %d", index+1, len(games)))
		free, err := d.isFree(ctx, g.ID)
		if errors.Is(err, errStoreUnlisted) {
			d.Skipped++ // not on the Steam store (delisted, test and beta apps): ignored
			continue
		}
		if err != nil {
			d.Problems = append(d.Problems, g.Name+" ("+g.ID+"): free/paid status unavailable; left to Steam")
			continue
		}
		if free {
			d.Skipped++
			continue
		}
		rawPath := filepath.Join(d.Home, "data", "cache", "lua", g.ID+".lua")
		raw, err := os.ReadFile(rawPath)
		if err != nil || !validLua(string(raw), g.ID) {
			raw = nil
			for _, url := range []string{"https://skynetclient.online/sky/lua/" + g.ID + ".lua", "https://raw.githubusercontent.com/steamtoolsapp/ManifestHub/" + g.ID + "/" + g.ID + ".lua", "https://raw.githubusercontent.com/SteamTools-Team/GameList/main/" + g.ID + ".lua"} {
				b, e := d.get(ctx, url, 2<<20)
				if e == nil && validLua(string(b), g.ID) {
					raw = b
					break
				}
			}
			if raw == nil {
				d.Problems = append(d.Problems, g.Name+" ("+g.ID+"): LUA unavailable or missing depot keys")
				continue
			}
			if err = atomicBytes(rawPath, raw); err != nil {
				return nil, err
			}
		}
		clean, err := sanitizeLua(string(raw))
		if err != nil {
			return nil, err
		}
		active := filepath.ToSlash(filepath.Join("data", "cache", "active-lua", g.ID+".lua"))
		if err = atomicBytes(filepath.Join(d.Home, filepath.FromSlash(active)), []byte(clean)); err != nil {
			return nil, err
		}
		plans = append(plans, Plan{"config/stplug-in/" + g.ID + ".lua", active})
		pairs := map[string]string{}
		for _, m := range luaPins.FindAllStringSubmatch(string(raw), -1) {
			pairs[m[1]] = m[2]
		}
		// These cached manifests are archive data, not an instruction to pin Steam's current branch.
		if acf, err := os.ReadFile(filepath.Join(g.Library, "steamapps", "appmanifest_"+g.ID+".acf")); err == nil {
			for _, m := range installedPins.FindAllStringSubmatch(string(acf), -1) {
				if pairs[m[1]] == "" {
					pairs[m[1]] = m[2]
				}
			}
		}
		if len(pairs) == 0 {
			d.Problems = append(d.Problems, g.Name+" ("+g.ID+"): no depot manifest IDs")
		}
		for depot, gid := range pairs {
			key := depot + "_" + gid
			if seen[key] {
				continue
			}
			seen[key] = true
			rel := "data/cache/manifests/" + key + ".manifest"
			cache := filepath.Join(d.Home, filepath.FromSlash(rel))
			b, err := os.ReadFile(cache)
			if err != nil || !validManifest(b) {
				b = nil
				for _, url := range []string{"https://manifest.luastools.xyz/m/" + depot + "/" + gid, "https://manifest.opensteamtool.com/" + gid, "https://manifest.steam.run/api/manifest/" + gid} {
					data, e := d.get(ctx, url, 64<<20)
					if e == nil && validManifest(data) {
						b = data
						break
					}
				}
				if b == nil {
					d.Problems = append(d.Problems, g.Name+" ("+g.ID+"): missing manifest "+key)
					continue
				}
				if err = atomicBytes(cache, b); err != nil {
					return nil, err
				}
			}
			plans = append(plans, Plan{"depotcache/" + key + ".manifest", rel})
		}
	}
	if len(plans) > 0 {
		for _, name := range []string{"OpenSteamTool.dll", "dwmapi.dll", "xinput1_4.dll"} {
			b, err := bundled.ReadFile(name)
			if err != nil {
				return nil, err
			}
			rel := "data/cache/dll/" + name
			if err = atomicBytes(filepath.Join(d.Home, filepath.FromSlash(rel)), b); err != nil {
				return nil, err
			}
			plans = append(plans, Plan{name, rel})
		}
	}
	sort.SliceStable(plans, func(i, j int) bool { return plans[i].Relative < plans[j].Relative })
	return plans, nil
}
func (d *Downloader) WriteReport(path string) error {
	header := "NextAcc - Missing Content\n" + time.Now().Format(time.RFC3339) + "\n\n"
	if len(d.Problems) == 0 {
		if b, err := os.ReadFile(path); err == nil && strings.HasPrefix(string(b), "NextAcc - Missing Content\n") {
			return os.Remove(path)
		}
		return nil
	}
	return atomicBytes(path, []byte(header+strings.Join(d.Problems, "\n")+"\n"))
}
func parseNumber(s string) int { v, _ := strconv.Atoi(s); return v }
