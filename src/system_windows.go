package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

var kernel = syscall.NewLazyDLL("kernel32.dll")
var user = syscall.NewLazyDLL("user32.dll")
var shell = syscall.NewLazyDLL("shell32.dll")
var advapi = syscall.NewLazyDLL("advapi32.dll")
var ole = syscall.NewLazyDLL("ole32.dll")

func wide(s string) *uint16 { p, _ := syscall.UTF16PtrFromString(s); return p }
func registryString(base uintptr, key, name string) string {
	var h uintptr
	r, _, _ := advapi.NewProc("RegOpenKeyExW").Call(base, uintptr(unsafe.Pointer(wide(key))), 0, 0x20019, uintptr(unsafe.Pointer(&h)))
	if r != 0 {
		return ""
	}
	defer advapi.NewProc("RegCloseKey").Call(h)
	var typ, size uint32
	r, _, _ = advapi.NewProc("RegQueryValueExW").Call(h, uintptr(unsafe.Pointer(wide(name))), 0, uintptr(unsafe.Pointer(&typ)), 0, uintptr(unsafe.Pointer(&size)))
	if r != 0 || size == 0 || size > 65536 || (typ != 1 && typ != 2) {
		return ""
	}
	b := make([]uint16, size/2+1)
	r, _, _ = advapi.NewProc("RegQueryValueExW").Call(h, uintptr(unsafe.Pointer(wide(name))), 0, 0, uintptr(unsafe.Pointer(&b[0])), uintptr(unsafe.Pointer(&size)))
	if r != 0 {
		return ""
	}
	return syscall.UTF16ToString(b)
}
func discoverSteam() string {
	type key struct {
		base       uintptr
		path, name string
		exe        bool
	}
	keys := []key{{0x80000001, `Software\Valve\Steam`, "SteamPath", false}, {0x80000001, `Software\Valve\Steam`, "SteamExe", true}, {0x80000002, `SOFTWARE\WOW6432Node\Valve\Steam`, "InstallPath", false}, {0x80000002, `SOFTWARE\Valve\Steam`, "InstallPath", false}}
	for _, k := range keys {
		path := strings.ReplaceAll(strings.Trim(registryString(k.base, k.path, k.name), `"`), "/", `\`)
		if k.exe {
			path = filepath.Dir(path)
		}
		if path == "" {
			continue
		}
		if _, err := os.Stat(filepath.Join(path, "Baslat.ps1")); err == nil && strings.EqualFold(filepath.Base(path), "NextAcc") {
			continue
		}
		if _, err := os.Stat(filepath.Join(path, "steam.exe")); err == nil {
			if _, err = os.Stat(filepath.Join(path, "steamapps", "libraryfolders.vdf")); err == nil {
				return path
			}
		}
	}
	return ""
}
func desktopFolder() string {
	var buffer [260]uint16
	r, _, _ := shell.NewProc("SHGetFolderPathW").Call(0, 0x10, 0, 0, uintptr(unsafe.Pointer(&buffer[0])))
	if r == 0 {
		return syscall.UTF16ToString(buffer[:])
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, "Desktop")
}
func pickFolder(owner uintptr, title string) string {
	type browseInfo struct {
		Owner, Root     uintptr
		Display         *uint16
		Title           *uint16
		Flags           uint32
		Callback, Param uintptr
		Image           int32
	}
	var buffer [260]uint16
	info := browseInfo{Owner: owner, Display: &buffer[0], Title: wide(title), Flags: 0x1 | 0x40 | 0x10}
	pidl, _, _ := shell.NewProc("SHBrowseForFolderW").Call(uintptr(unsafe.Pointer(&info)))
	if pidl == 0 {
		return ""
	}
	defer ole.NewProc("CoTaskMemFree").Call(pidl)
	var path [260]uint16
	ok, _, _ := shell.NewProc("SHGetPathFromIDListW").Call(pidl, uintptr(unsafe.Pointer(&path[0])))
	if ok == 0 {
		return ""
	}
	return syscall.UTF16ToString(path[:])
}
func isAdmin() bool {
	var token syscall.Token
	process, err := syscall.GetCurrentProcess()
	if err != nil {
		return false
	}
	if err := syscall.OpenProcessToken(process, syscall.TOKEN_QUERY, &token); err != nil {
		return false
	}
	defer token.Close()
	var elevated, size uint32
	err = syscall.GetTokenInformation(token, syscall.TokenElevation, (*byte)(unsafe.Pointer(&elevated)), 4, &size)
	return err == nil && elevated != 0
}
func elevate() error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	r, _, _ := shell.NewProc("ShellExecuteW").Call(0, uintptr(unsafe.Pointer(wide("runas"))), uintptr(unsafe.Pointer(wide(exe))), 0, uintptr(unsafe.Pointer(wide(filepath.Dir(exe)))), 1)
	if r <= 32 {
		return errors.New("Yönetici izni verilmedi")
	}
	return nil
}

type processEntry struct {
	Size, Usage, ID         uint32
	DefaultHeap             uintptr
	Module, Threads, Parent uint32
	Priority                int32
	Flags                   uint32
	Exe                     [260]uint16
}

type processRecord struct {
	ID   uint32
	Name string
}

var errProcessGone = errors.New("Process exited")

func processSnapshot() ([]processRecord, error) {
	snap, _, err := kernel.NewProc("CreateToolhelp32Snapshot").Call(2, 0)
	if snap == ^uintptr(0) {
		return nil, err
	}
	defer syscall.CloseHandle(syscall.Handle(snap))
	p := processEntry{Size: uint32(unsafe.Sizeof(processEntry{}))}
	r, _, callErr := kernel.NewProc("Process32FirstW").Call(snap, uintptr(unsafe.Pointer(&p)))
	entries := []processRecord{}
	for r != 0 {
		entries = append(entries, processRecord{p.ID, strings.ToLower(syscall.UTF16ToString(p.Exe[:]))})
		r, _, callErr = kernel.NewProc("Process32NextW").Call(snap, uintptr(unsafe.Pointer(&p)))
	}
	if callErr != syscall.Errno(18) && callErr != syscall.Errno(0) {
		return nil, callErr
	}
	return entries, nil
}
func imageFromHandle(handle uintptr) (string, error) {
	var buf [32768]uint16
	size := uint32(len(buf))
	ok, _, err := kernel.NewProc("QueryFullProcessImageNameW").Call(handle, 0, uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&size)))
	if ok != 0 {
		return syscall.UTF16ToString(buf[:size]), nil
	}
	var code uint32
	valid, _, _ := kernel.NewProc("GetExitCodeProcess").Call(handle, uintptr(unsafe.Pointer(&code)))
	if valid != 0 && code != 259 {
		return "", errProcessGone
	}
	return "", err
}
func processImage(id uint32) (string, error) {
	handle, _, err := kernel.NewProc("OpenProcess").Call(0x1000, 0, uintptr(id))
	if handle == 0 {
		return "", err
	}
	defer syscall.CloseHandle(syscall.Handle(handle))
	return imageFromHandle(handle)
}
func processStillExists(expected processRecord) (bool, error) {
	entries, err := processSnapshot()
	if err != nil {
		return false, err
	}
	for _, p := range entries {
		if p.ID == expected.ID && p.Name == expected.Name {
			return true, nil
		}
	}
	return false, nil
}
func collectSteamProcesses(root string, entries []processRecord, lookup func(uint32) (string, error), exists func(processRecord) (bool, error)) ([]uint32, error) {
	ids := []uint32{}
	prefix := strings.ToLower(filepath.Clean(root)) + string(os.PathSeparator)
	for _, p := range entries {
		if p.Name != "steam.exe" && p.Name != "steamwebhelper.exe" {
			continue
		}
		image, err := lookup(p.ID)
		if err != nil {
			if errors.Is(err, errProcessGone) {
				continue
			}
			alive, checkErr := exists(p)
			if checkErr == nil && !alive {
				continue
			}
			return nil, fmt.Errorf("Steam süreci okunamadı (%s, PID %d): %v. Steam'i kapatıp yeniden deneyin", p.Name, p.ID, err)
		}
		if strings.HasPrefix(strings.ToLower(filepath.Clean(image)), prefix) {
			ids = append(ids, p.ID)
		} else {
			return nil, errors.New("Başka bir Steam kurulumu açık. Önce ondan çıkın")
		}
	}
	return ids, nil
}
func steamProcesses(root string) ([]uint32, error) {
	entries, err := processSnapshot()
	if err != nil {
		return nil, err
	}
	return collectSteamProcesses(root, entries, processImage, processStillExists)
}
func stopSteam(ctx context.Context, root string) error {
	ids, err := steamProcesses(root)
	if err != nil || len(ids) == 0 {
		return err
	}
	hasMain := false
	for _, id := range ids {
		if image, e := processImage(id); e == nil && strings.EqualFold(filepath.Base(image), "steam.exe") {
			hasMain = true
		}
	}
	if hasMain {
		cmd := exec.Command(filepath.Join(root, "steam.exe"), "-shutdown")
		cmd.Dir = root
		cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
		if err = cmd.Start(); err == nil {
			go cmd.Wait()
		}
	}
	until := time.Now().Add(10 * time.Second)
	for time.Now().Before(until) {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
		ids, err = steamProcesses(root)
		if err != nil {
			return err
		}
		if len(ids) == 0 {
			return nil
		}
	}
	for _, id := range ids {
		h, _, openErr := kernel.NewProc("OpenProcess").Call(0x1|0x1000|0x100000, 0, uintptr(id))
		if h == 0 {
			alive, checkErr := processStillExists(processRecord{id, "steam.exe"})
			if checkErr == nil && !alive {
				alive, checkErr = processStillExists(processRecord{id, "steamwebhelper.exe"})
			}
			if checkErr == nil && !alive {
				continue
			}
			return fmt.Errorf("Steam kapatılamadı (PID %d): %v", id, openErr)
		}
		// Verify image on the same handle used for termination, preventing PID-reuse mistakes.
		image, imageErr := imageFromHandle(h)
		if imageErr != nil {
			syscall.CloseHandle(syscall.Handle(h))
			if errors.Is(imageErr, errProcessGone) {
				continue
			}
			return imageErr
		}
		prefix := strings.ToLower(filepath.Clean(root)) + string(os.PathSeparator)
		if !strings.HasPrefix(strings.ToLower(filepath.Clean(image)), prefix) {
			syscall.CloseHandle(syscall.Handle(h))
			return errors.New("Steam süreç kimliği değişti; işlem durduruldu")
		}
		killed, _, killErr := kernel.NewProc("TerminateProcess").Call(h, 0)
		if killed != 0 {
			kernel.NewProc("WaitForSingleObject").Call(h, 3000)
		}
		if killed == 0 {
			var code uint32
			valid, _, _ := kernel.NewProc("GetExitCodeProcess").Call(h, uintptr(unsafe.Pointer(&code)))
			if valid != 0 && code != 259 {
				killed = 1
			}
		}
		syscall.CloseHandle(syscall.Handle(h))
		if killed == 0 {
			return fmt.Errorf("Steam kapanmadı (PID %d): %v", id, killErr)
		}
	}
	ids, err = steamProcesses(root)
	if err != nil {
		return err
	}
	if len(ids) > 0 {
		return fmt.Errorf("Steam kapanmadı (%d süreç)", len(ids))
	}
	return nil
}
func launchSteam(root string) error {
	cmd := exec.Command(filepath.Join(root, "steam.exe"))
	cmd.Dir = root
	if err := cmd.Start(); err != nil {
		return err
	}
	go cmd.Wait()
	return nil
}
func inventoryRoots() []string {
	bits, _, _ := kernel.NewProc("GetLogicalDrives").Call()
	roots := []string{}
	for i := 0; i < 26; i++ {
		if i == 2 || bits&(1<<i) == 0 {
			continue
		}
		roots = append(roots, fmt.Sprintf("%c:\\", 'A'+i))
	}
	return roots
}
