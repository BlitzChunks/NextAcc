package main

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func put(t *testing.T, path, text string) {
	t.Helper()
	if err := atomicBytes(path, []byte(text)); err != nil {
		t.Fatal(err)
	}
}
func fixture(t *testing.T) (*Engine, string) {
	t.Helper()
	home := t.TempDir()
	steam := t.TempDir()
	put(t, filepath.Join(steam, "steam.exe"), "fixture")
	put(t, filepath.Join(steam, "steamapps", "libraryfolders.vdf"), `"libraryfolders" { "0" { "path" "`+strings.ReplaceAll(steam, `\`, `\\`)+`" "apps" { "100" "1" } } }`)
	e, err := OpenEngine(home)
	if err != nil {
		t.Fatal(err)
	}
	if err = e.SetSteam(steam); err != nil {
		t.Fatal(err)
	}
	return e, steam
}
func TestModeRoundTripPreservesActualGameUpdates(t *testing.T) {
	e, steam := fixture(t)
	dll := filepath.Join(steam, "dwmapi.dll")
	put(t, dll, "original DLL")
	put(t, filepath.Join(e.Home, "data", "cache", "dll"), "packaged DLL")
	lua := `addappid(100)
addappid(101,0,"` + strings.Repeat("a", 64) + `")` + "\n"
	put(t, filepath.Join(e.Home, "data", "cache", "lua"), lua)
	acf := filepath.Join(steam, "steamapps", "appmanifest_100.acf")
	game := filepath.Join(steam, "steamapps", "common", "Game", "game.bin")
	put(t, acf, "old ACF")
	put(t, game, "old game")
	if err := e.Enter([]Plan{{"dwmapi.dll", "data/cache/dll"}, {"config/stplug-in/100.lua", "data/cache/lua"}}); err != nil {
		t.Fatal(err)
	}
	if e.Snapshot().Mode != "update" {
		t.Fatal("Mode not update")
	}
	put(t, acf, "new ACF written by Steam")
	put(t, game, "new game written by Steam")
	if err := e.Restore(); err != nil {
		t.Fatal(err)
	}
	// Original mode leaves no NextAcc file in Steam: the earlier DLL is parked in LocalAppData.
	if _, err := os.Stat(dll); !os.IsNotExist(err) {
		t.Fatal("DLL left in the Steam folder")
	}
	b, _ := os.ReadFile(filepath.Join(e.Home, "data", "parked", "dwmapi.dll"))
	if string(b) != "original DLL" {
		t.Fatal("Original DLL not parked")
	}
	if _, err := os.Stat(filepath.Join(steam, "config", "stplug-in", "100.lua")); !os.IsNotExist(err) {
		t.Fatal("Owned LUA was not returned")
	}
	for path, want := range map[string]string{acf: "new ACF written by Steam", game: "new game written by Steam"} {
		b, _ = os.ReadFile(path)
		if string(b) != want {
			t.Fatal("Real Steam update was reverted")
		}
	}
	if err := e.Enter([]Plan{{"dwmapi.dll", "data/cache/dll"}, {"config/stplug-in/100.lua", "data/cache/lua"}}); err != nil {
		t.Fatal("Cache re-entry failed", err)
	}
	if _, err := os.Stat(filepath.Join(e.Home, "data", "parked")); !os.IsNotExist(err) {
		t.Fatal("Parked files not moved back on entering Update mode")
	}
	if err := e.Restore(); err != nil {
		t.Fatal(err)
	}
	b, _ = os.ReadFile(filepath.Join(e.Home, "data", "parked", "dwmapi.dll"))
	if string(b) != "original DLL" {
		t.Fatal("Original DLL lost after a second round trip")
	}
	if _, err := os.Stat(filepath.Join(steam, "config", "stplug-in")); !os.IsNotExist(err) {
		t.Fatal("Empty plugin folder left in Steam")
	}
}
func TestCrashRecoveryAndOriginalFileOwnership(t *testing.T) {
	e, steam := fixture(t)
	put(t, filepath.Join(steam, "dwmapi.dll"), "original")
	put(t, filepath.Join(e.Home, "data", "cache", "dll"), "active")
	if err := e.Enter([]Plan{{"dwmapi.dll", "data/cache/dll"}}); err != nil {
		t.Fatal(err)
	}
	e.State.Mode = "entering"
	if err := e.save(); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenEngine(e.Home)
	if err != nil {
		t.Fatal(err)
	}
	if err = reopened.Restore(); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(e.Home, "data", "parked", "dwmapi.dll"))
	if string(b) != "original" {
		t.Fatal("Crash recovery failed")
	}
	// Identical pre-existing files must not be removed when returning to original mode.
	put(t, filepath.Join(e.Home, "data", "cache", "same"), "original")
	if err = reopened.Enter([]Plan{{"dwmapi.dll", "data/cache/same"}}); err != nil {
		t.Fatal(err)
	}
	if len(reopened.State.Files) != 0 {
		t.Fatal("Took ownership of identical original")
	}
	if err = reopened.Restore(); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(filepath.Join(e.Home, "data", "parked", "dwmapi.dll")); err != nil {
		t.Fatal(err)
	}
}
func TestPathTraversalAndBackupCorruptionAreRejected(t *testing.T) {
	e, steam := fixture(t)
	if err := e.Enter([]Plan{{"../escape", "data/cache/nope"}}); err == nil {
		t.Fatal("Traversal accepted")
	}
	put(t, filepath.Join(steam, "dwmapi.dll"), "original")
	put(t, filepath.Join(e.Home, "data", "cache", "dll"), "active")
	if err := e.Enter([]Plan{{"dwmapi.dll", "data/cache/dll"}}); err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Join(e.Home, filepath.FromSlash(e.State.Files[0].Backup)), "corrupted")
	if err := e.Restore(); err == nil {
		t.Fatal("Corrupt backup accepted")
	}
	b, _ := os.ReadFile(filepath.Join(steam, "dwmapi.dll"))
	if string(b) != "active" {
		t.Fatal("Mutated target after corruption")
	}
}
func TestVDFOnlyAppIDsAndNoManifestPins(t *testing.T) {
	e, steam := fixture(t)
	_ = e
	put(t, filepath.Join(steam, "steamapps", "appmanifest_999.acf"), `"AppState" { "appid" "999" }`)
	games, err := readGames(steam)
	if err != nil || len(games) != 1 || games[0].ID != "100" {
		t.Fatal("VDF App ID authority failed", games, err)
	}
	raw := `addappid(100)
addappid(101,0,"` + strings.Repeat("a", 64) + `")
setManifestid(101,"12345")
os.execute("unwanted")
`
	clean, err := sanitizeLua(raw)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.ToLower(clean), "setmanifestid(") || strings.Contains(clean, "os.execute") {
		t.Fatal("Executable extras or manifest pin survived")
	}
	if !strings.Contains(clean, "addappid(101,0,") {
		t.Fatal("Depot key was lost")
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (fn roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return fn(r) }
func TestFreeGamesNeverRequestLuaOrManifest(t *testing.T) {
	d := NewDownloader(t.TempDir(), func(string) {})
	d.HTTP = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		t.Fatal("Free game made network request", r.URL)
		return nil, nil
	})}
	plans, err := d.Prepare(context.Background(), []Game{{ID: "730"}, {ID: "570"}, {ID: "578080"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(plans) != 0 || d.Skipped != 3 {
		t.Fatal("Free games modified plan", plans, d.Skipped)
	}
}
func TestStoreFreeGameIsExcludedAndCached(t *testing.T) {
	home := t.TempDir()
	d := NewDownloader(home, func(string) {})
	calls := 0
	d.HTTP = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.URL.Host != "store.steampowered.com" {
			t.Fatal("Requested content for free game")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"999":{"success":true,"data":{"is_free":true}}}`))}, nil
	})}
	for i := 0; i < 2; i++ {
		plans, err := d.Prepare(context.Background(), []Game{{ID: "999"}})
		if err != nil || len(plans) != 0 {
			t.Fatal(plans, err)
		}
	}
	if calls != 1 {
		t.Fatal("Store cache not reused", calls)
	}
}
func TestManifestValidation(t *testing.T) {
	b := make([]byte, 12)
	binary.LittleEndian.PutUint32(b, 0x71F617D0)
	binary.LittleEndian.PutUint32(b[8:], 0x32C415AB)
	if !validManifest(b) || validManifest([]byte("<html>")) {
		t.Fatal("Invalid manifest validation")
	}
}
func TestInventoryPartsKeepAllDeepRecords(t *testing.T) {
	records := make([]GameRecord, 21001)
	for i := range records {
		records[i] = GameRecord{Kind: "dir", Drive: "D:", Root: "Games/Örnek", Path: strings.Repeat("Veri/Örnek/", 8) + string(rune(0x1000+i))}
	}
	parts := gameInventoryParts(records, false)
	if len(parts) < 2 {
		t.Fatal("No multipart framing")
	}
	count := 0
	for i, p := range parts {
		b, _ := json.Marshal(p)
		if len(b) > 1024*1024 || p.PartIndex != i || p.PartCount != len(parts) || p.CollectionID != parts[0].CollectionID ||
			p.ConsentVersion != "game-manifests-v1" || p.SchemaVersion != 2 || strings.Contains(string(b), `"directories"`) {
			t.Fatal("Invalid part")
		}
		count += len(p.Records)
	}
	if count != len(records) {
		t.Fatal("Record loss")
	}
}

func TestNeverManagesGameFilesOrAppManifests(t *testing.T) {
	for _, path := range []string{"steamapps/appmanifest_100.acf", "steamapps/libraryfolders.vdf", "steamapps/common/Game/file.bin", "config/loginusers.vdf", "depotcache/../config/x"} {
		if allowedManagedPath(path) {
			t.Fatal("Protected Steam path accepted", path)
		}
	}
}
func TestFirstShareOfferIsRememberedLocally(t *testing.T) {
	e, _ := fixture(t)
	if e.Snapshot().ShareOffered {
		t.Fatal("Unexpected first-run state")
	}
	if err := e.MarkShareOffered(); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenEngine(e.Home)
	if err != nil || !reopened.Snapshot().ShareOffered {
		t.Fatal("First offer was not persisted", err)
	}
}

func TestPurgeRemovesNextAccFilesAndKeepsSteamFiles(t *testing.T) {
	e, steam := fixture(t)
	for _, name := range []string{"OpenSteamTool.dll", "xinput1_4.dll", "dwmapi.dll", "steamclient.dll", "config/stplug-in/123.lua", "config/stplug-in/notes.txt", "depotcache/1_2.manifest", "depotcache/3_4.manifest"} {
		put(t, filepath.Join(steam, filepath.FromSlash(name)), "x")
	}
	put(t, filepath.Join(e.Home, "data", "cache", "manifests", "1_2.manifest"), "x")
	put(t, filepath.Join(e.Home, "data", "cache", "lua", "123.lua"), "x")
	if err := e.Purge(); err != nil {
		t.Fatal(err)
	}
	exists := func(rel string) bool {
		_, err := os.Stat(filepath.Join(steam, filepath.FromSlash(rel)))
		return err == nil
	}
	for _, gone := range []string{"OpenSteamTool.dll", "xinput1_4.dll", "dwmapi.dll", "config/stplug-in/123.lua", "depotcache/1_2.manifest"} {
		if exists(gone) {
			t.Fatal("Not removed", gone)
		}
	}
	for _, kept := range []string{"steam.exe", "steamclient.dll", "config/stplug-in/notes.txt", "depotcache/3_4.manifest"} {
		if !exists(kept) {
			t.Fatal("Steam file removed", kept)
		}
	}
	if _, err := os.Stat(filepath.Join(e.Home, "data", "cache")); !os.IsNotExist(err) {
		t.Fatal("Cache not cleared")
	}
}
