package main

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/orz-i/Gaoge-Agent-Machine/workbench/internal/candidate"
)

func stageVerified(src, dest, expected string) error {
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(data)
	if hex.EncodeToString(sum[:]) != expected {
		return errors.New("GAM bytes differ from the verified candidate")
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	return os.WriteFile(dest, data, 0o755)
}

// Inspect the archive, not just the staging directory, before claiming parity.
func verifyZIP(path string, asset candidate.Asset, manifest []byte) (err error) {
	archive, err := zip.OpenReader(path)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, archive.Close()) }()
	for name, expected := range map[string][]byte{"gam.exe": nil, "BUNDLE.json": manifest} {
		f, err := archive.Open(name)
		if err != nil {
			return err
		}
		if expected == nil {
			h := sha256.New()
			_, err = io.Copy(h, f)
			if err == nil && hex.EncodeToString(h.Sum(nil)) != asset.SHA256 {
				err = errors.New("archived GAM differs from candidate")
			}
		} else {
			var data []byte
			data, err = io.ReadAll(f)
			if err == nil && !bytes.Equal(data, expected) {
				err = fmt.Errorf("archived %s differs from verified manifest", name)
			}
		}
		if err = errors.Join(err, f.Close()); err != nil {
			return err
		}
	}
	return nil
}
