package main

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestExitedSteamProcessDoesNotBlockRestore(t *testing.T) {
	root := t.TempDir()
	entries := []processRecord{{1, "steam.exe"}, {2, "steamwebhelper.exe"}}
	ids, err := collectSteamProcesses(root, entries, func(id uint32) (string, error) {
		if id == 1 {
			return filepath.Join(root, "steam.exe"), nil
		}
		return "", syscall.Errno(87)
	}, func(processRecord) (bool, error) { return false, nil })
	if err != nil || len(ids) != 1 || ids[0] != 1 {
		t.Fatal("Exited helper blocked restore", ids, err)
	}
	ids, err = collectSteamProcesses(root, []processRecord{{2, "steamwebhelper.exe"}}, func(uint32) (string, error) { return "", errProcessGone }, func(processRecord) (bool, error) { t.Fatal("Unnecessary second snapshot"); return false, nil })
	if err != nil || len(ids) != 0 {
		t.Fatal(ids, err)
	}
}
func TestAccessDeniedForLiveProcessRemainsAnError(t *testing.T) {
	_, err := collectSteamProcesses(t.TempDir(), []processRecord{{2, "steamwebhelper.exe"}}, func(uint32) (string, error) { return "", syscall.ERROR_ACCESS_DENIED }, func(processRecord) (bool, error) { return true, nil })
	if err == nil {
		t.Fatal("Silently ignored live inaccessible Steam")
	}
}
func TestDifferentSteamStillBlocksMutation(t *testing.T) {
	_, err := collectSteamProcesses(t.TempDir(), []processRecord{{2, "steam.exe"}}, func(uint32) (string, error) { return filepath.Join(t.TempDir(), "steam.exe"), nil }, func(processRecord) (bool, error) { return true, nil })
	if err == nil {
		t.Fatal("Accepted another Steam installation")
	}
}
func TestProcessSnapshotFailureRemainsAnError(t *testing.T) {
	_, err := collectSteamProcesses(t.TempDir(), []processRecord{{2, "steam.exe"}}, func(uint32) (string, error) { return "", syscall.ERROR_ACCESS_DENIED }, func(processRecord) (bool, error) { return false, errors.New("snapshot failed") })
	if err == nil {
		t.Fatal("Ignored unknown process state")
	}
}
func TestReadOnlyLiveSteamEnumeration(t *testing.T) {
	entries, err := processSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) == 0 {
		t.Fatal("Process snapshot unexpectedly empty")
	}
	// Lookup the current test process to verify the Win32 query path without touching Steam.
	image, err := processImage(uint32(os.Getpid()))
	if err != nil || image == "" {
		t.Fatal(image, err)
	}
}
