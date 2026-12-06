package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

type ManagedFile struct {
	Relative      string `json:"relative"`
	Cache         string `json:"cache"`
	Backup        string `json:"backup,omitempty"`
	OriginalHash  string `json:"originalHash,omitempty"`
	InstalledHash string `json:"installedHash"`
	HadOriginal   bool   `json:"hadOriginal"`
	Restored      bool   `json:"restored"`
}
type State struct {
	Version      int           `json:"version"`
	SteamRoot    string        `json:"steamRoot"`
	Mode         string        `json:"mode"`
	ShareOffered bool          `json:"shareOffered"`
	Session      string        `json:"session,omitempty"`
	Files        []ManagedFile `json:"files,omitempty"`
}
type Plan struct{ Relative, Cache string }
type Engine struct {
	mu    sync.Mutex
	Home  string
	State State
}

func OpenEngine(home string) (*Engine, error) {
	full, err := filepath.Abs(home)
	if err != nil {
		return nil, err
	}
	e := &Engine{Home: full, State: State{Version: 1, Mode: "original"}}
	if err = os.MkdirAll(filepath.Join(full, "data"), 0700); err != nil {
		return nil, err
	}
	b, err := os.ReadFile(e.stateFile())
	if err == nil {
		if err = json.Unmarshal(b, &e.State); err != nil {
			return nil, err
		}
		if e.State.Version != 1 {
			return nil, errors.New("Unsupported state file version")
		}
	}
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	switch e.State.Mode {
	case "original", "update", "entering", "restoring":
	default:
		return nil, errors.New("Unknown saved mode")
	}
	return e, nil
}
func (e *Engine) stateFile() string { return filepath.Join(e.Home, "data", "state.json") }
func (e *Engine) save() error       { return atomicJSON(e.stateFile(), e.State) }
func (e *Engine) Snapshot() State {
	e.mu.Lock()
	defer e.mu.Unlock()
	s := e.State
	s.Files = append([]ManagedFile(nil), s.Files...)
	return s
}
func (e *Engine) SetSteam(root string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.State.Mode != "original" {
		return errors.New("Return to original mode before changing Steam")
	}
	full, err := filepath.Abs(root)
	if err != nil {
		return err
	}
	full, err = filepath.EvalSymlinks(full)
	if err != nil {
		return err
	}
	if _, err = os.Stat(filepath.Join(full, "steam.exe")); err != nil {
		return errors.New("Selected folder does not contain steam.exe")
	}
	if _, err = os.Stat(filepath.Join(full, "steamapps", "libraryfolders.vdf")); err != nil {
		return errors.New("Selected Steam folder has no steamapps/libraryfolders.vdf")
	}
	if strings.EqualFold(full, e.Home) {
		return errors.New("Steam and NextAcc application folders must differ")
	}
	e.State.SteamRoot = full
	return e.save()
}
func (e *Engine) MarkShareOffered() error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.State.ShareOffered = true
	return e.save()
}
func digest(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }
func fileHash(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err = io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
func atomicJSON(path string, value any) error {
	b, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	return atomicBytes(path, b)
}
func atomicBytes(path string, b []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".nextacc-*")
	if err != nil {
		return err
	}
	temp := f.Name()
	defer os.Remove(temp)
	if _, err = f.Write(b); err != nil {
		f.Close()
		return err
	}
	if err = f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	return os.Rename(temp, path)
}
func safePath(root, relative string) (string, error) {
	if relative == "" || filepath.IsAbs(relative) || filepath.VolumeName(relative) != "" {
		return "", errors.New("Invalid managed path")
	}
	path := filepath.Join(root, filepath.FromSlash(relative))
	rel, err := filepath.Rel(root, path)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return "", errors.New("Path escapes managed root")
	}
	// Never follow a junction/symlink from either the Steam or data tree.
	current := filepath.Clean(root)
	if st, err := os.Lstat(current); err == nil && st.Mode()&os.ModeSymlink != 0 {
		return "", errors.New("Managed root is a link")
	}
	for _, part := range strings.Split(rel, string(os.PathSeparator)) {
		current = filepath.Join(current, part)
		st, err := os.Lstat(current)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return "", err
		}
		if st.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("Managed path is a link: %s", relative)
		}
	}
	return path, nil
}
func allowedManagedPath(relative string) bool {
	path := strings.ToLower(filepath.ToSlash(relative))
	if path == "opensteamtool.dll" || path == "dwmapi.dll" || path == "xinput1_4.dll" {
		return true
	}
	if strings.HasPrefix(path, "config/stplug-in/") && strings.HasSuffix(path, ".lua") {
		return digits.MatchString(strings.TrimSuffix(strings.TrimPrefix(path, "config/stplug-in/"), ".lua"))
	}
	if strings.HasPrefix(path, "depotcache/") && strings.HasSuffix(path, ".manifest") {
		parts := strings.Split(strings.TrimSuffix(strings.TrimPrefix(path, "depotcache/"), ".manifest"), "_")
		return len(parts) == 2 && digits.MatchString(parts[0]) && digits.MatchString(parts[1])
	}
	return false
}
func (e *Engine) Enter(plans []Plan) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.State.Mode != "original" {
		return errors.New("Original mode is required")
	}
	if e.State.SteamRoot == "" {
		return errors.New("Steam is not configured")
	}
	// Files parked by the last return to Original mode go back first, so the plan below sees them.
	if err := e.unpark(); err != nil {
		return err
	}
	session := fmt.Sprintf("%d", time.Now().UnixNano())
	entries := []ManagedFile{}
	seen := map[string]bool{}
	// Back up and validate the entire plan before changing any Steam file.
	for _, p := range plans {
		if !allowedManagedPath(p.Relative) {
			return errors.New("Refusing to manage Steam game/state files")
		}
		key := strings.ToLower(filepath.Clean(p.Relative))
		if seen[key] {
			return errors.New("Duplicate managed path")
		}
		seen[key] = true
		target, err := safePath(e.State.SteamRoot, p.Relative)
		if err != nil {
			return err
		}
		cache, err := safePath(e.Home, p.Cache)
		if err != nil {
			return err
		}
		content, err := os.ReadFile(cache)
		if err != nil {
			return err
		}
		item := ManagedFile{Relative: p.Relative, Cache: p.Cache, InstalledHash: digest(content)}
		old, err := os.ReadFile(target)
		if err == nil {
			if digest(old) == item.InstalledHash {
				continue
			} // An identical pre-existing cache is not owned by NextAcc.
			item.HadOriginal = true
			item.OriginalHash = digest(old)
			item.Backup = filepath.ToSlash(filepath.Join("data", "backups", session, p.Relative))
			backup, err := safePath(e.Home, item.Backup)
			if err != nil {
				return err
			}
			if err = atomicBytes(backup, old); err != nil {
				return err
			}
		} else if !os.IsNotExist(err) {
			return err
		}
		entries = append(entries, item)
	}
	e.State.Session = session
	e.State.Files = entries
	e.State.Mode = "entering"
	if err := e.save(); err != nil {
		return err
	}
	for _, item := range entries {
		target, err := safePath(e.State.SteamRoot, item.Relative)
		if err != nil {
			return err
		}
		cache, err := safePath(e.Home, item.Cache)
		if err != nil {
			return err
		}
		content, err := os.ReadFile(cache)
		if err != nil {
			return err
		}
		if err = atomicBytes(target, content); err != nil {
			return err
		}
	}
	e.State.Mode = "update"
	return e.save()
}
func (e *Engine) Restore() error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.State.Mode == "original" {
		return nil
	}
	e.State.Mode = "restoring"
	if err := e.save(); err != nil {
		return err
	}
	for i := len(e.State.Files) - 1; i >= 0; i-- {
		item := &e.State.Files[i]
		if !allowedManagedPath(item.Relative) {
			return errors.New("Invalid recovery journal path")
		}
		if item.Restored {
			continue
		}
		target, err := safePath(e.State.SteamRoot, item.Relative)
		if err != nil {
			return err
		}
		current, readErr := os.ReadFile(target)
		if readErr != nil && !os.IsNotExist(readErr) {
			return readErr
		}
		if readErr == nil {
			if item.HadOriginal && digest(current) == item.OriginalHash {
				item.Restored = true
				if err = e.save(); err != nil {
					return err
				}
				continue
			}
			// Preserve every managed active file before reverting its location.
			returned, err := safePath(e.Home, filepath.ToSlash(filepath.Join("data", "returned", e.State.Session, item.Relative)))
			if err != nil {
				return err
			}
			if err = atomicBytes(returned, current); err != nil {
				return err
			}
			if strings.HasSuffix(strings.ToLower(item.Relative), ".manifest") && validManifest(current) {
				cache, err := safePath(e.Home, item.Cache)
				if err != nil {
					return err
				}
				if err = atomicBytes(cache, current); err != nil {
					return err
				}
			}
			if strings.HasSuffix(strings.ToLower(item.Relative), ".lua") {
				if cleaned, err := sanitizeLua(string(current)); err == nil {
					cache, err := safePath(e.Home, item.Cache)
					if err != nil {
						return err
					}
					if err = atomicBytes(cache, []byte(cleaned)); err != nil {
						return err
					}
				}
			}
		}
		if item.HadOriginal {
			backup, err := safePath(e.Home, item.Backup)
			if err != nil {
				return err
			}
			original, err := os.ReadFile(backup)
			if err != nil {
				return err
			}
			if digest(original) != item.OriginalHash {
				return errors.New("Original backup failed hash verification")
			}
			if err = atomicBytes(target, original); err != nil {
				return err
			}
		} else if readErr == nil {
			if err = os.Remove(target); err != nil {
				return err
			}
		}
		item.Restored = true
		if err = e.save(); err != nil {
			return err
		}
	}
	// Steam's appmanifest, libraryfolders and game files are deliberately not reverted.
	e.State.Mode = "original"
	e.State.Files = nil
	if err := e.save(); err != nil {
		return err
	}
	return e.park()
}

// Purge returns to Original mode, then removes what NextAcc (and earlier versions of it) leave
// in the Steam folder: the three module DLLs, numeric LUA files in config/stplug-in and the depot
// manifests NextAcc downloaded. It then clears the download cache so the next Update mode
// downloads everything again. Files the journal recorded as pre-existing originals are kept;
// Steam's own files are never touched. Steam must be stopped first.
func (e *Engine) Purge() error {
	e.mu.Lock()
	keep := map[string]bool{}
	for _, f := range e.State.Files {
		if f.HadOriginal {
			keep[strings.ToLower(filepath.ToSlash(f.Relative))] = true
		}
	}
	root := e.State.SteamRoot
	e.mu.Unlock()
	if err := e.Restore(); err != nil {
		return err
	}
	remove := func(relative string) error {
		if keep[strings.ToLower(relative)] || !allowedManagedPath(relative) {
			return nil
		}
		target, err := safePath(root, relative)
		if err != nil {
			return err
		}
		if err = os.Remove(target); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	if root != "" {
		for _, name := range []string{"OpenSteamTool.dll", "dwmapi.dll", "xinput1_4.dll"} {
			if err := remove(name); err != nil {
				return err
			}
		}
		luas, _ := os.ReadDir(filepath.Join(root, "config", "stplug-in"))
		for _, f := range luas {
			if err := remove("config/stplug-in/" + f.Name()); err != nil {
				return err
			}
		}
		manifests, _ := os.ReadDir(filepath.Join(e.Home, "data", "cache", "manifests"))
		for _, f := range manifests {
			if err := remove("depotcache/" + f.Name()); err != nil {
				return err
			}
		}
	}
	for _, dir := range []string{"cache", "returned", "parked"} {
		if err := os.RemoveAll(filepath.Join(e.Home, "data", dir)); err != nil {
			return err
		}
	}
	_ = os.Remove(filepath.Join(e.Home, "data", "content-summary.json"))
	return nil
}

// parkedFiles lists the NextAcc files in the Steam folder: the three module DLLs (Steam ships none
// of them), numeric LUA files in config/stplug-in and the depot manifests NextAcc downloaded.
func (e *Engine) parkedFiles() []string {
	root := e.State.SteamRoot
	files := []string{}
	for _, name := range []string{"OpenSteamTool.dll", "dwmapi.dll", "xinput1_4.dll"} {
		if _, err := os.Stat(filepath.Join(root, name)); err == nil {
			files = append(files, name)
		}
	}
	luas, _ := os.ReadDir(filepath.Join(root, "config", "stplug-in"))
	for _, f := range luas {
		if rel := "config/stplug-in/" + f.Name(); !f.IsDir() && allowedManagedPath(rel) {
			files = append(files, rel)
		}
	}
	manifests, _ := os.ReadDir(filepath.Join(e.Home, "data", "cache", "manifests"))
	for _, f := range manifests {
		rel := "depotcache/" + f.Name()
		if _, err := os.Stat(filepath.Join(root, "depotcache", f.Name())); err == nil && allowedManagedPath(rel) {
			files = append(files, rel)
		}
	}
	return files
}

// moveFile moves a file between drives (Steam folder and LocalAppData): copy, then delete.
func moveFile(from, to string) error {
	b, err := os.ReadFile(from)
	if err != nil {
		return err
	}
	if err = atomicBytes(to, b); err != nil {
		return err
	}
	return os.Remove(from)
}

// park moves every NextAcc file out of the Steam folder into data/parked after the return to
// Original mode, so the original Steam folder holds nothing of NextAcc. Caller holds e.mu.
func (e *Engine) park() error {
	if e.State.SteamRoot == "" {
		return nil
	}
	for _, rel := range e.parkedFiles() {
		from, err := safePath(e.State.SteamRoot, rel)
		if err != nil {
			return err
		}
		to, err := safePath(e.Home, filepath.ToSlash(filepath.Join("data", "parked", rel)))
		if err != nil {
			return err
		}
		if err = moveFile(from, to); err != nil {
			return err
		}
	}
	plugins := filepath.Join(e.State.SteamRoot, "config", "stplug-in")
	if rest, err := os.ReadDir(plugins); err == nil && len(rest) == 0 {
		_ = os.Remove(plugins)
	}
	return nil
}

// unpark moves the parked files back into the Steam folder before Update mode is entered. A
// file Steam already has at that path wins and the parked copy is dropped. Caller holds e.mu.
func (e *Engine) unpark() error {
	base := filepath.Join(e.Home, "data", "parked")
	err := filepath.WalkDir(base, func(full string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(base, full)
		if err != nil || !allowedManagedPath(rel) {
			return nil
		}
		target, err := safePath(e.State.SteamRoot, filepath.ToSlash(rel))
		if err != nil {
			return err
		}
		if _, err = os.Stat(target); err == nil {
			return os.Remove(full)
		}
		return moveFile(full, target)
	})
	if err != nil {
		return err
	}
	return os.RemoveAll(base)
}
