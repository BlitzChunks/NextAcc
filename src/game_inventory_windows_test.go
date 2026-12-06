package main

import (
	"context"
	"encoding/json"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func int64p(v int64) *int64 { return &v }

func TestGameRootGroupingAndStableFingerprint(t *testing.T) {
	items := []GameRecord{
		{Kind: "dir", Drive: "D:", Path: "Library"},
		{Kind: "file", Drive: "D:", Path: "Library/Alpha/Binaries/Win64/play.exe", FileVersion: "1.2", Size: int64p(10)},
		{Kind: "file", Drive: "D:", Path: "Library/Alpha/steam_appid.txt", SteamAppID: "123"},
		{Kind: "issue", Drive: "D:", Path: "Library/Alpha", Reason: "unreadable"},
		{Kind: "file", Drive: "D:", Path: "Library/Beta/run.exe"},
		{Kind: "issue", Drive: "D:", Path: "Library/Elsewhere", Reason: "linkSkipped"},
		{Kind: "file", Drive: "D:", Path: "setup.exe"},
		{Kind: "file", Drive: "D:", Path: "ONLINE/Steam/steam.exe"},
		{Kind: "file", Drive: "D:", Path: "ONLINE/Steam/steamapps/common/Gamma/gamma.exe"},
		{Kind: "file", Drive: "D:", Path: "ONLINE/Steam/steamapps/common/Delta/bin/x64/delta.exe"},
		{Kind: "file", Drive: "D:", Path: "ONLINE/Steam/steamapps/common/Delta/engine.dll"},
	}
	records := gameRecords(items, nil)
	want := map[string]int{"Library/Alpha": 2, "Library/Beta": 1, "ONLINE/Steam": 1,
		"ONLINE/Steam/steamapps/common/Gamma": 1, "ONLINE/Steam/steamapps/common/Delta": 2}
	discovery := 0
	for _, r := range records {
		switch r.Kind {
		case "manifest":
			n, ok := want[r.Root]
			if !ok || *r.EntryCount != n {
				t.Fatal("Unexpected game root", r.Root, *r.EntryCount)
			}
			if *r.IssueCount != 0 {
				t.Fatal("Scan issues must not be sent", r)
			}
			delete(want, r.Root)
		case "discoveryIssue":
			discovery++
		}
	}
	if len(want) != 0 || discovery != 0 {
		t.Fatal("Incorrect game grouping", want, records)
	}
	a := []GameRecord{{Kind: "file", Path: "RUN.exe", FileVersion: "1"}, {Kind: "dir", Path: "bin"}}
	b := []GameRecord{a[1], a[0]}
	b[1].Path = "run.EXE"
	if manifestHash(a) != manifestHash(b) {
		t.Fatal("Fingerprint must ignore order and path case")
	}
	b[1].FileVersion = "2"
	if manifestHash(a) == manifestHash(b) {
		t.Fatal("Version must affect fingerprint")
	}
	b[1].FileVersion = "1"
	b[1].Size = int64p(5)
	if manifestHash(a) == manifestHash(b) {
		t.Fatal("EXE size must affect fingerprint")
	}
	parts := gameInventoryParts(records, true)
	data, err := json.Marshal(parts[0])
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), `"directories"`) || !strings.Contains(string(data), `"size":10`) {
		t.Fatal(string(data))
	}
	if path := os.Getenv("NEXTACC_SYNTHETIC_MANIFEST"); path != "" {
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
}

func writeTree(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for name, body := range files {
		full := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(full), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestSameFolderOnTwoDrivesIsTwoRoots(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, map[string]string{"Tool/tool.exe": "MZ", "Tool/data/list.txt": "x"})
	records := []GameRecord{}
	for _, drive := range []string{"A:", "E:"} {
		found, _, err := scanGameDrive(context.Background(), root, drive)
		if err != nil {
			t.Fatal(err)
		}
		records = append(records, found...)
	}
	headers := map[string]string{}
	for _, r := range records {
		if r.Kind == "manifest" {
			headers[r.Drive] = r.Root
		} else if headers[r.Drive] != r.Root {
			t.Fatal("Record grouped under another drive's root", r)
		}
	}
	if len(headers) != 2 {
		t.Fatal("Drives merged", headers)
	}
}

func TestRootFilesAreListedWithoutChangingRoots(t *testing.T) {
	root := t.TempDir()
	files := map[string]string{
		"Games/Alpha/alpha.exe":           "MZ",
		"Games/Alpha/engine.dll":          "x",
		"Games/Alpha/alpha_tr.xpak":       "x",
		"Games/Alpha/README":              "x",
		"Games/Alpha/Data/deep.bin":       "x",
		"Games/Alpha/Binaries/hidden.rpf": "x",
		"top.txt":                         "x",
		// A library folder whose own level holds only a tool EXE and a text file.
		"OYUNLAR/NextAcc.exe": "MZ",
		"OYUNLAR/liste.dat":   "x",
		"OYUNLAR/One/one.exe": "MZ",
		"OYUNLAR/Two/two.exe": "MZ",
	}
	for i := 0; i < 10; i++ {
		files["OYUNLAR/One/d/"+string(rune('a'+i))+".dll"] = "x"
		files["OYUNLAR/Two/d/"+string(rune('a'+i))+".dll"] = "x"
	}
	writeTree(t, root, files)
	records, partial, err := scanGameDrive(context.Background(), root, "D:")
	if err != nil || partial {
		t.Fatal("Scan failed", err, partial)
	}
	byRoot := map[string]map[string]GameRecord{}
	for _, r := range records {
		if r.Kind == "manifest" {
			byRoot[r.Root] = map[string]GameRecord{"": r}
		} else if r.Root != "" {
			byRoot[r.Root][r.Path] = r
		}
	}
	if len(byRoot) != 4 || byRoot["OYUNLAR/One"] == nil || byRoot["OYUNLAR/Two"] == nil {
		t.Fatal("Root files changed the roots", byRoot)
	}
	alpha := byRoot["Games/Alpha"]
	for _, name := range []string{"alpha_tr.xpak", "README"} {
		if f, ok := alpha[name]; !ok || f.Kind != "file" || f.Size != nil || f.FileVersion != "" {
			t.Fatal("Root file missing or carries metadata", name, f)
		}
	}
	for _, name := range []string{"Data/deep.bin", "Binaries/hidden.rpf"} {
		if _, ok := alpha[name]; ok {
			t.Fatal("Nested non-game file listed", name)
		}
	}
	if _, ok := byRoot["OYUNLAR"]["liste.dat"]; !ok {
		t.Fatal("Library-level file missing", byRoot["OYUNLAR"])
	}
	// alpha.exe, engine.dll, Data, Binaries, alpha_tr.xpak, README
	if n := *alpha[""].EntryCount; n != 6 || n != len(alpha)-1 {
		t.Fatal("Root file count wrong", n, alpha)
	}
}

func TestLibraryFolderWithToolExeIsSplitButGamesAreNot(t *testing.T) {
	items := []GameRecord{
		{Kind: "file", Drive: "E:", Path: "OYUNLAR/NextAcc.exe", Size: int64p(1)},
		// Counter-Strike style: two data children with their own EXE, but the root has DLLs.
		{Kind: "file", Drive: "E:", Path: "OYUNLAR/CS/hl.exe"},
		{Kind: "file", Drive: "E:", Path: "OYUNLAR/CS/hw.dll"},
		{Kind: "file", Drive: "E:", Path: "OYUNLAR/CS/cstrike/cstrike.exe"},
		{Kind: "file", Drive: "E:", Path: "OYUNLAR/CS/valve/valve.exe"},
		// Unreal style: the game child's EXE is lifted out of Binaries/Win64, so it is not a game.
		{Kind: "file", Drive: "E:", Path: "OYUNLAR/Unreal/Unreal.exe"},
		{Kind: "file", Drive: "E:", Path: "OYUNLAR/Unreal/Unreal/Binaries/Win64/Unreal-Win64-Shipping.exe"},
		{Kind: "file", Drive: "E:", Path: "OYUNLAR/Unreal/EasyAntiCheat/EasyAntiCheat_EOS_Setup.exe"},
	}
	for i := 0; i < 12; i++ {
		for _, child := range []string{"CS/cstrike", "CS/valve", "Unreal/Unreal/Content", "Unreal/EasyAntiCheat"} {
			items = append(items, GameRecord{Kind: "dir", Drive: "E:", Path: "OYUNLAR/" + child + "/d" + string(rune('a'+i))})
		}
	}
	roots := map[string]int{}
	for _, r := range gameRecords(items, nil) {
		if r.Kind == "manifest" {
			roots[r.Root] = *r.EntryCount
		}
	}
	if len(roots) != 3 || roots["OYUNLAR"] != 1 || roots["OYUNLAR/CS"] == 0 || roots["OYUNLAR/Unreal"] == 0 {
		t.Fatal("Library split wrong", roots)
	}
}

func TestCollectDriveItemsKeepsGameFilesAndSkipsNoise(t *testing.T) {
	root := t.TempDir()
	files := map[string]string{
		"Games/Alpha/alpha.exe":                       "MZ",
		"Games/Alpha/data.pak":                        "x",
		"Games/Alpha/readme.txt":                      "skip",
		"Games/Alpha/steam_appid.txt":                 string(rune(0xfeff)) + "480\r\n",
		"$RECYCLE.BIN/old.exe":                        "MZ",
		"Steam/steamapps/workshop/content/1/mod.dll":  "x",
		"Steam/steamapps/common/Beta/beta.exe":        "MZZZ",
		"Steam/steamapps/common/Beta/Beta_Data/a.cfg": "x",
	}
	for name, body := range files {
		full := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(full), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	items, partial, err := collectDriveItems(context.Background(), root, "D:")
	if err != nil || partial {
		t.Fatal("Scan failed", err, partial)
	}
	seen := map[string]GameRecord{}
	for _, item := range items {
		seen[item.Path] = item
	}
	for _, skipped := range []string{"Games/Alpha/readme.txt", "$RECYCLE.BIN", "$RECYCLE.BIN/old.exe", "Steam/steamapps/workshop"} {
		if _, ok := seen[skipped]; ok {
			t.Fatal("Noise collected", skipped)
		}
	}
	if exe := seen["Games/Alpha/alpha.exe"]; exe.Kind != "file" || exe.Size == nil || *exe.Size != 2 {
		t.Fatal("EXE size missing", exe)
	}
	if id := seen["Games/Alpha/steam_appid.txt"]; id.SteamAppID != "480" || id.Size != nil {
		t.Fatal("Steam app id missing or size on a non-EXE", id)
	}
	roots := map[string]bool{}
	for _, r := range gameRecords(items, nil) {
		if r.Kind == "manifest" {
			roots[r.Root] = true
		}
	}
	if len(roots) != 2 || !roots["Games/Alpha"] || !roots["Steam/steamapps/common/Beta"] {
		t.Fatal("Unexpected roots", roots)
	}
}

func TestScanGameDrivesNeverReadsSystemDrive(t *testing.T) {
	records, partial, err := scanGameDrives(context.Background(), []string{`C:\`, `c:\Games`})
	if err != nil || partial || len(records) != 0 {
		t.Fatal("System drive scanned", len(records), partial, err)
	}
}

func TestExeVersionResourceReader(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if _, err = exeFileVersion(exe); err != nil {
		t.Fatal(err)
	}
}

func TestIdentifyEntriesKeepsMarkersAndCapsRepeats(t *testing.T) {
	group := []GameRecord{
		{Kind: "dir", Path: "bin"}, {Kind: "dir", Path: "bin/x64"},
		{Kind: "file", Path: "steam_appid.txt", SteamAppID: "1"},
		{Kind: "file", Path: "launcher.exe", Size: int64p(1)},
		{Kind: "file", Path: "bin/x64/game.exe", Size: int64p(2)},
		{Kind: "file", Path: "a/b/c/d/too_deep.exe"},
		{Kind: "file", Path: "bin/x64/engine.dll"},
		{Kind: "file", Path: "Launch.bat"},
		{Kind: "file", Path: "cover.png"},
	}
	for i := 0; i < 120; i++ {
		group = append(group, GameRecord{Kind: "file", Path: "z" + strconv.Itoa(1000+i) + ".ff"}, GameRecord{Kind: "file", Path: "x" + strconv.Itoa(i) + ".dll"})
	}
	got := map[string]bool{}
	ff := 0
	for _, e := range identifyEntries(group) {
		got[e.Path] = true
		if path.Ext(e.Path) == ".ff" {
			ff++
		}
	}
	for _, want := range []string{"bin", "steam_appid.txt", "launcher.exe", "bin/x64/game.exe", "Launch.bat", "x119.dll"} {
		if !got[want] {
			t.Fatal("Missing", want)
		}
	}
	for _, skip := range []string{"bin/x64", "a/b/c/d/too_deep.exe", "bin/x64/engine.dll", "cover.png", "z1050.ff"} {
		if got[skip] {
			t.Fatal("Unexpected", skip)
		}
	}
	if ff != perExtensionLimit || !got["z1049.ff"] {
		t.Fatal("Per-extension cap wrong", ff)
	}
}

func TestExcludedFoldersAreNeverEntered(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, map[string]string{"Games/Alpha/alpha.exe": "MZ", "Torrent/Beta/beta.exe": "MZ", "Games/Alpha/DRIVERS/x.dll": "x"})
	items, _, err := collectDriveItems(context.Background(), root, "D:")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range items {
		if strings.HasPrefix(e.Path, "Torrent") || strings.Contains(e.Path, "DRIVERS") {
			t.Fatal("Excluded folder entered", e.Path)
		}
	}
	if !excludedFolders["program files"] {
		t.Fatal("excluded-folders.json not embedded")
	}
}

func TestShareRunsOncePerPC(t *testing.T) {
	home := t.TempDir()
	if shareCompleted(home) {
		t.Fatal("Nothing sent yet")
	}
	if err := os.MkdirAll(filepath.Join(home, "data"), 0700); err != nil {
		t.Fatal(err)
	}
	write := func(status string) {
		b, _ := json.Marshal(map[string]string{"status": status})
		if err := os.WriteFile(filepath.Join(home, "data", "inventory-status.json"), b, 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("incomplete")
	if shareCompleted(home) {
		t.Fatal("Incomplete upload must be retried")
	}
	write("complete")
	if !shareCompleted(home) {
		t.Fatal("Complete upload must stop further sends")
	}
}
