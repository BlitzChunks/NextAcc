package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func localApplicationHome() (string, error) {
	root := os.Getenv("LOCALAPPDATA")
	if root == "" || !filepath.IsAbs(root) {
		return "", errors.New("LOCALAPPDATA is unavailable")
	}
	return filepath.Join(root, "NextAcc"), nil
}

// Rename the entire legacy tree atomically, preserving relative journal paths.
// Never merge competing journals or replace existing recovery backups.
func migratePortableData(portable, home string) error {
	source := filepath.Join(portable, "data")
	target := filepath.Join(home, "data")
	if strings.EqualFold(filepath.Clean(source), filepath.Clean(target)) {
		return nil
	}
	info, err := os.Lstat(source)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return errors.New("Legacy data must be a regular directory")
	}
	if _, err = os.Lstat(target); err == nil {
		return errors.New("Both portable and LocalAppData data exist; migration stopped to preserve recovery backups")
	} else if !os.IsNotExist(err) {
		return err
	}
	if err = os.MkdirAll(home, 0700); err != nil {
		return err
	}
	if err = os.Rename(source, target); err != nil {
		return fmt.Errorf("Unable to relocate legacy data safely: %w", err)
	}
	return nil
}
