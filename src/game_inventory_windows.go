package main

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf16"
	"unsafe"
)

type GameRecord struct {
	Kind        string `json:"kind"`
	Drive       string `json:"drive"`
	Root        string `json:"root,omitempty"`
	Path        string `json:"path,omitempty"`
	Reason      string `json:"reason,omitempty"`
	FileVersion string `json:"fileVersion,omitempty"`
	Size        *int64 `json:"size,omitempty"`
	SteamAppID  string `json:"steamAppId,omitempty"`
	Fingerprint string `json:"fingerprint,omitempty"`
	EntryCount  *int   `json:"entryCount,omitempty"`
	IssueCount  *int   `json:"issueCount,omitempty"`
}

func (r GameRecord) MarshalJSON() ([]byte, error) {
	type plain GameRecord
	b, err := json.Marshal(plain(r))
	if err != nil {
		return nil, err
	}
	if r.Kind != "issue" || r.Path != "" {
		return b, nil
	}
	var fields map[string]json.RawMessage
	if err = json.Unmarshal(b, &fields); err != nil {
		return nil, err
	}
	fields["path"] = json.RawMessage(`""`)
	return json.Marshal(fields)
}

var numericSteamID = regexp.MustCompile(`^[1-9][0-9]{0,9}$`)

// Collected file types; everything else is skipped without being recorded.
const collectedExtensions = "|.exe|.dll|.ini|.cfg|.asi|.pak|.vpk|.acf|"

// Folders a game root is lifted out of: Game/bin/x64/game.exe belongs to Game.
const binaryFolders = "|bin|binaries|win32|win64|x86|x64|game|shipping|"

// Steam library folders that hold no installed game (partial downloads, caches, mods).
const skippedSteamFolders = "|downloading|temp|shadercache|workshop|compatdata|"

// Owner-maintained folder names skipped at any depth (excluded-folders.json, embedded at build;
// build.ps1 copies the same list into Share-Inventory.ps1).
//
//go:embed excluded-folders.json
var excludedFoldersJSON []byte

var excludedFolders = func() map[string]bool {
	var list struct {
		Folders []string `json:"folders"`
	}
	if err := json.Unmarshal(excludedFoldersJSON, &list); err != nil {
		panic("excluded-folders.json: " + err.Error())
	}
	names := map[string]bool{}
	for _, name := range list.Folders {
		names[strings.ToLower(strings.TrimSpace(name))] = true
	}
	return names
}()

// Drive-root folders that never hold games: system, recycle and Store-protected areas.
func skippedDriveFolder(name string) bool {
	n := strings.ToLower(name)
	return strings.HasPrefix(n, "$") || n == "system volume information" || n == "windows" || n == "windowsapps" || n == "wpsystem"
}

func validInventoryPath(s string) bool {
	if len(utf16.Encode([]rune(s))) > 32767 {
		return false
	}
	for _, r := range s {
		if r < 32 || r == '\\' || r == ':' {
			return false
		}
	}
	return true
}

var (
	versionDLL         = syscall.NewLazyDLL("version.dll")
	getFileVersionSize = versionDLL.NewProc("GetFileVersionInfoSizeW")
	getFileVersionInfo = versionDLL.NewProc("GetFileVersionInfoW")
	queryVersionValue  = versionDLL.NewProc("VerQueryValueW")
)

func exeFileVersion(name string) (string, error) {
	var unused uint32
	size, _, _ := getFileVersionSize.Call(uintptr(unsafe.Pointer(wide(name))), uintptr(unsafe.Pointer(&unused)))
	if size == 0 {
		return "", nil
	}
	if size > 16*1024*1024 {
		return "", errors.New("Version resource too large")
	}
	b := make([]byte, size)
	ok, _, err := getFileVersionInfo.Call(uintptr(unsafe.Pointer(wide(name))), 0, size, uintptr(unsafe.Pointer(&b[0])))
	if ok == 0 {
		return "", err
	}
	var translation unsafe.Pointer
	var length uint32
	ok, _, _ = queryVersionValue.Call(uintptr(unsafe.Pointer(&b[0])), uintptr(unsafe.Pointer(wide(`\VarFileInfo\Translation`))), uintptr(unsafe.Pointer(&translation)), uintptr(unsafe.Pointer(&length)))
	if ok == 0 || length < 4 {
		return "", nil
	}
	words := unsafe.Slice((*uint16)(translation), 2)
	query := fmt.Sprintf(`\StringFileInfo\%04x%04x\FileVersion`, words[0], words[1])
	var text unsafe.Pointer
	ok, _, _ = queryVersionValue.Call(uintptr(unsafe.Pointer(&b[0])), uintptr(unsafe.Pointer(wide(query))), uintptr(unsafe.Pointer(&text)), uintptr(unsafe.Pointer(&length)))
	if ok == 0 || length == 0 || length > 65536 {
		return "", nil
	}
	s := syscall.UTF16ToString(unsafe.Slice((*uint16)(text), int(length)))
	s = strings.TrimSpace(strings.Map(func(r rune) rune {
		if r < 32 {
			return ' '
		}
		return r
	}, s))
	units := utf16.Encode([]rune(s))
	if len(units) > 128 {
		units = units[:128]
		if units[127] >= 0xd800 && units[127] <= 0xdbff {
			units = units[:127]
		}
	}
	return string(utf16.Decode(units)), nil
}

// collectDriveItems walks one drive (or a test folder standing in for it) and returns its
// folders and collected files with paths relative to root. Links are listed, never followed.
func collectDriveItems(ctx context.Context, root, drive string) ([]GameRecord, bool, error) {
	items := []GameRecord{}
	partial := false
	issue := func(p, reason string) {
		partial = true
		if p != "" && p != "." {
			items = append(items, GameRecord{Kind: "issue", Drive: drive, Path: p, Reason: reason})
		}
	}
	err := filepath.WalkDir(root, func(full string, d os.DirEntry, walkErr error) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		rel, e := filepath.Rel(root, full)
		if e != nil {
			partial = true
			if d != nil && d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if rel == "." {
			if walkErr != nil {
				partial = true // drive not ready or unreadable
			}
			return nil
		}
		rel = filepath.ToSlash(rel)
		parent := path.Dir(rel)
		if !validInventoryPath(rel) {
			issue(parent, "invalidPath")
			if d != nil && d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if walkErr != nil {
			issue(rel, "unreadable")
			return nil
		}
		name := d.Name()
		if d.IsDir() && ((parent == "." && skippedDriveFolder(name)) || excludedFolders[strings.ToLower(name)] ||
			(strings.EqualFold(path.Base(parent), "steamapps") && strings.Contains(skippedSteamFolders, "|"+strings.ToLower(name)+"|"))) {
			return filepath.SkipDir
		}
		ext := strings.ToLower(filepath.Ext(name))
		marker := strings.EqualFold(name, "steam_appid.txt")
		if !d.IsDir() && !marker && (ext == "" || !strings.Contains(collectedExtensions, "|"+ext+"|")) {
			return nil
		}
		info, e := d.Info()
		if e != nil {
			issue(rel, "unreadable")
			return nil
		}
		attrs, ok := info.Sys().(*syscall.Win32FileAttributeData)
		if d.Type()&(os.ModeSymlink|os.ModeIrregular) != 0 || (ok && attrs.FileAttributes&0x400 != 0) {
			issue(rel, "linkSkipped")
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		item := GameRecord{Drive: drive, Path: rel, Kind: "dir"}
		if !d.IsDir() {
			item.Kind = "file"
			if ext == ".exe" {
				size := info.Size()
				item.Size = &size
				item.FileVersion, e = exeFileVersion(full)
			} else if marker && info.Size() <= 64 {
				var b []byte
				b, e = os.ReadFile(full)
				if e == nil {
					id := strings.TrimSpace(strings.TrimPrefix(string(b), string(rune(0xfeff))))
					if numericSteamID.MatchString(id) {
						item.SteamAppID = id
					}
				}
			}
			if e != nil {
				issue(rel, "metadataUnreadable")
			}
		}
		items = append(items, item)
		return nil
	})
	return items, partial, err
}

// collectRootFiles lists the regular files directly inside each game root that the walk skipped
// (extensions outside collectedExtensions), so root data markers such as .xpak, .bin or .rpf are
// visible as in NextPlay's Stage 1 manifest. Only names are recorded: no size, version or content.
func collectRootFiles(ctx context.Context, base, drive string, roots map[string]string, items []GameRecord) ([]GameRecord, bool, error) {
	seen := map[string]bool{}
	for _, e := range items {
		seen[strings.ToLower(e.Path)] = true
	}
	keys := []string{}
	for key := range roots {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	files := []GameRecord{}
	partial := false
	for _, key := range keys {
		if err := ctx.Err(); err != nil {
			return nil, partial, err
		}
		root := roots[key]
		entries, err := os.ReadDir(filepath.Join(base, filepath.FromSlash(root)))
		for _, d := range entries {
			rel := root + "/" + d.Name()
			if d.Type().IsRegular() && !seen[strings.ToLower(rel)] && validInventoryPath(rel) {
				files = append(files, GameRecord{Kind: "file", Drive: drive, Path: rel})
			}
		}
		if err != nil {
			partial = true
			files = append(files, GameRecord{Kind: "issue", Drive: drive, Path: root, Reason: "unreadable"})
		}
	}
	return files, partial, nil
}

// scanGameDrives collects every drive letter except C:, in the given order.
func scanGameDrives(ctx context.Context, roots []string) ([]GameRecord, bool, error) {
	records := []GameRecord{}
	partial := false
	for _, root := range roots {
		drive := strings.ToUpper(filepath.VolumeName(root))
		if len(drive) != 2 || drive[1] != ':' || drive == "C:" {
			continue
		}
		found, incomplete, err := scanGameDrive(ctx, root, drive)
		if err != nil {
			return nil, partial, err
		}
		records = append(records, found...)
		partial = partial || incomplete
	}
	return records, partial, nil
}

// scanGameDrive walks one drive (or a test folder standing in for it) and groups it into game
// roots. Grouping is per drive: the same folder path on two drives is two different roots.
func scanGameDrive(ctx context.Context, base, drive string) ([]GameRecord, bool, error) {
	items, partial, err := collectDriveItems(ctx, base, drive)
	if err != nil {
		return nil, partial, err
	}
	extra, missed, err := collectRootFiles(ctx, base, drive, gameRoots(items), items)
	if err != nil {
		return nil, partial, err
	}
	return gameRecords(items, extra), partial || missed, nil
}

func ordinalLess(a, b string) bool {
	x, y := utf16.Encode([]rune(a)), utf16.Encode([]rune(b))
	for i := 0; i < len(x) && i < len(y); i++ {
		if x[i] != y[i] {
			return x[i] < y[i]
		}
	}
	return len(x) < len(y)
}
func manifestHash(entries []GameRecord) string {
	lines := []string{}
	for _, e := range entries {
		line := strings.Join([]string{e.Kind, strings.ToLower(e.Path), e.FileVersion, e.SteamAppID}, "\x00")
		if e.Size != nil {
			line += "\x00" + strconv.FormatInt(*e.Size, 10)
		}
		lines = append(lines, line)
	}
	sort.Slice(lines, func(i, j int) bool { return ordinalLess(lines[i], lines[j]) })
	sum := sha256.Sum256([]byte("game-manifest-v1\n" + strings.Join(lines, "\n")))
	return hex.EncodeToString(sum[:])
}

// steamGameRoot returns the "<library>/steamapps/common/<game>" prefix of dir, or "".
func steamGameRoot(dir string) string {
	parts := strings.Split(dir, "/")
	for i := 0; i+2 < len(parts); i++ {
		if strings.EqualFold(parts[i], "steamapps") && strings.EqualFold(parts[i+1], "common") {
			return strings.Join(parts[:i+3], "/")
		}
	}
	return ""
}

// Child folders that belong to a game even when they hold their own EXE.
const helperFolders = "|_redist|redist|_commonredist|redistributables|directx|vcredist|support|uninstall|__installer|installer|easyanticheat|battleye|launcher|tools|engine|"

// libraryFolders returns the candidate roots that are game libraries rather than games: no
// collected non-EXE file directly inside (a stray tool EXE such as NextAcc.exe is allowed), and
// at least two non-helper child folders with their own EXE or steam_appid.txt and >= 10 entries.
func libraryFolders(items []GameRecord, candidates map[string]string) map[string]bool {
	type child struct {
		entries int
		direct  bool
	}
	rootFiles := map[string]int{}
	children := map[string]map[string]*child{}
	for _, e := range items {
		if e.Kind != "dir" && e.Kind != "file" {
			continue
		}
		p := strings.ToLower(e.Path)
		for a := path.Dir(p); a != "."; a = path.Dir(a) {
			if _, ok := candidates[a]; !ok {
				continue
			}
			rel := p[len(a)+1:]
			first, rest, nested := strings.Cut(rel, "/")
			if !nested {
				if e.Kind == "file" && !strings.HasSuffix(rel, ".exe") {
					rootFiles[a]++
				}
				continue
			}
			if children[a] == nil {
				children[a] = map[string]*child{}
			}
			c := children[a][first]
			if c == nil {
				c = &child{}
				children[a][first] = c
			}
			c.entries++
			if e.Kind == "file" && !strings.Contains(rest, "/") && (strings.HasSuffix(rest, ".exe") || rest == "steam_appid.txt") {
				c.direct = true
			}
		}
	}
	libraries := map[string]bool{}
	for key := range candidates {
		games := 0
		for name, c := range children[key] {
			if c.direct && c.entries >= 10 && !strings.Contains(helperFolders, "|"+name+"|") {
				games++
			}
		}
		if rootFiles[key] == 0 && games >= 2 {
			libraries[key] = true
		}
	}
	return libraries
}

// gameRoots returns the game roots of ONE drive's walked items (lower-case key → root path). A
// root is the folder of an EXE or steam_appid.txt, lifted out of binary folders (bin, Win64 ...).
// A root inside another root belongs to the outer one, except Steam library games, which are
// always their own root, and roots inside a library folder (see libraryFolders). Files on the
// drive root never define a game.
func gameRoots(items []GameRecord) map[string]string {
	candidates := map[string]string{}
	for _, e := range items {
		if e.Kind != "file" || (!strings.HasSuffix(strings.ToLower(e.Path), ".exe") && !strings.EqualFold(path.Base(e.Path), "steam_appid.txt")) {
			continue
		}
		root := steamGameRoot(path.Dir(e.Path))
		if root == "" {
			root = path.Dir(e.Path)
			for root != "." && strings.Contains(binaryFolders, "|"+strings.ToLower(path.Base(root))+"|") {
				root = path.Dir(root)
			}
		}
		if root != "." {
			candidates[strings.ToLower(root)] = root
		}
	}
	libraries := libraryFolders(items, candidates)
	roots := map[string]string{}
	for key, root := range candidates {
		nested := false
		if steamGameRoot(root) != root {
			for parent := path.Dir(root); parent != "."; parent = path.Dir(parent) {
				if _, ok := candidates[strings.ToLower(parent)]; ok && !libraries[strings.ToLower(parent)] {
					nested = true
					break
				}
			}
		}
		if !nested {
			roots[key] = root
		}
	}
	return roots
}

// gameRecords groups ONE drive's walked items, plus the root-level files listed for those roots
// (collectRootFiles), into manifests. Roots come from the walked items only, so the extra files
// never change which folders are roots. Items outside every root are dropped; their issues stay
// as discoveryIssue records.
func gameRecords(items, rootFiles []GameRecord) []GameRecord {
	candidates := gameRoots(items)
	groups := map[string][]GameRecord{}
	for key := range candidates {
		groups[key] = []GameRecord{}
	}
	records := []GameRecord{}
	for _, e := range slices.Concat(items, rootFiles) {
		root := e.Path
		for {
			if _, ok := groups[strings.ToLower(root)]; ok {
				break
			}
			if root == "." {
				root = ""
				break
			}
			root = path.Dir(root)
		}
		if root == "" {
			if e.Kind == "issue" {
				e.Kind = "discoveryIssue"
				records = append(records, e)
			}
			continue
		}
		if strings.EqualFold(root, e.Path) && e.Kind == "dir" {
			continue
		}
		key := strings.ToLower(root)
		e.Root = candidates[key]
		e.Path = strings.TrimPrefix(e.Path[len(root):], "/")
		groups[key] = append(groups[key], e)
	}
	roots := []string{}
	for key := range groups {
		roots = append(roots, key)
	}
	sort.Strings(roots)
	records = []GameRecord{} // scan issues are not sent; the envelope's truncated flag remains
	for _, key := range roots {
		entries := identifyEntries(groups[key])
		if len(entries) == 0 {
			continue
		}
		count, issues := len(entries), 0
		records = append(records, GameRecord{Kind: "manifest", Drive: entries[0].Drive, Root: candidates[key], Fingerprint: manifestHash(entries), EntryCount: &count, IssueCount: &issues})
		records = append(records, entries...)
	}
	return records
}

// File types never sent: images, documents, logs and dumps, shortcuts, archives and
// installers, saves and certificates. They vary per cafe and identify nothing. Scripts and
// text files (.bat, .ps1, .cmd, .txt) are kept: catalog profiles use some as markers.
const ignoredExtensions = "|.log|.dmp|.bak|.tmp|.old|.orig|.ico|.jpg|.jpeg|.png|.bmp|.gif|.pdf|.doc|.docx|.rtf|.htm|.html|.nfo|.url|.lnk|.zip|.rar|.7z|.cab|.msi|.reg|.vbs|.py|.db|.sav|.pdb|.crt|.pem|.csv|"

// Root files kept per other extension (alphabetical), so 56,000 .ff files become 50.
const perExtensionLimit = 50

// identifyEntries keeps what Identify needs from one game root's records (owner rules,
// 2026-12-04, measured on the owner's disks: 278 of 279 catalog matches kept at ~5% of the data):
//   - every folder name at the root;
//   - every root EXE (version, size) and DLL, and steam_appid.txt;
//   - other root files except ignoredExtensions, at most perExtensionLimit per extension;
//   - every EXE up to three folders deep (version, size), like NextPlay's Stage 1;
//   - nothing else below the root.
func identifyEntries(group []GameRecord) []GameRecord {
	var out []GameRecord
	others := map[string][]GameRecord{}
	for _, e := range group {
		depth := strings.Count(e.Path, "/")
		name := strings.ToLower(path.Base(e.Path))
		ext := path.Ext(name)
		switch {
		case e.Kind == "dir" && depth == 0:
			out = append(out, e)
		case e.Kind != "file":
		case ext == ".exe" && depth <= 3:
			out = append(out, e)
		case depth > 0:
		case ext == ".dll" || name == "steam_appid.txt":
			out = append(out, e)
		case ext == "" || !strings.Contains(ignoredExtensions, "|"+ext+"|"):
			others[ext] = append(others[ext], e)
		}
	}
	exts := []string{}
	for ext := range others {
		exts = append(exts, ext)
	}
	sort.Strings(exts)
	for _, ext := range exts {
		list := others[ext]
		sort.SliceStable(list, func(i, j int) bool { return list[i].Path < list[j].Path })
		if len(list) > perExtensionLimit {
			list = list[:perExtensionLimit]
		}
		out = append(out, list...)
	}
	return out
}

func gameInventoryParts(records []GameRecord, partial bool) []InventoryPart {
	groups := [][]GameRecord{}
	current := []GameRecord{}
	size := 1024
	for _, r := range records {
		b, _ := json.Marshal(r)
		if len(current) > 0 && size+len(b)+1 > 512*1024 {
			groups = append(groups, current)
			current = []GameRecord{}
			size = 1024
		}
		current = append(current, r)
		size += len(b) + 1
	}
	if len(current) > 0 {
		groups = append(groups, current)
	}
	collection, captured := uuid(), time.Now().UTC().Format(time.RFC3339Nano)
	parts := []InventoryPart{}
	for i, g := range groups {
		parts = append(parts, InventoryPart{SchemaVersion: 2, SubmissionID: uuid(), ConsentVersion: gameManifestConsentVersion, CapturedAt: captured, Truncated: partial, CollectionID: collection, PartIndex: i, PartCount: len(groups), Records: g})
	}
	return parts
}

// sendGameInventory is the sharing button's job: scan all drives except C:, upload the game roots.
func sendGameInventory(ctx context.Context, home string, roots []string) error {
	if err := checkGameInventorySupport(ctx); err != nil {
		return err
	}
	records, partial, err := scanGameDrives(ctx, roots)
	if err != nil {
		return err
	}
	games := 0
	for _, r := range records {
		if r.Kind == "manifest" {
			games++
		}
	}
	if games == 0 {
		return errors.New("No game folders found on drives other than C:")
	}
	return uploadInventoryParts(ctx, home, gameInventoryParts(records, partial), len(records), partial)
}

// Check protocol compatibility before scanning: the API must accept game manifests with EXE size
// and root files of any extension.
func checkGameInventorySupport(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, "GET", strings.TrimSuffix(inventoryEndpoint, "/inventory")+"/health", nil)
	if err != nil {
		return err
	}
	client := &http.Client{Timeout: 15 * time.Second}
	res, err := client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	var health struct {
		OK         bool     `json:"ok"`
		Configured bool     `json:"collectionConfigured"`
		Schemas    []string `json:"inventorySchemas"`
		Fields     []string `json:"manifestFileFields"`
		RootFiles  bool     `json:"manifestRootFiles"`
	}
	if res.StatusCode != 200 || json.NewDecoder(io.LimitReader(res.Body, 65536)).Decode(&health) != nil || !health.OK || !health.Configured {
		return errors.New("Inventory service is unavailable; no scan started")
	}
	if !slices.Contains(health.Schemas, gameManifestConsentVersion) || !slices.Contains(health.Fields, "size") || !health.RootFiles {
		return errors.New("Inventory API update required for game manifests with EXE size and root files; no scan started")
	}
	return nil
}
