package mock

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestOpenProfilesCreatesMocksDir(t *testing.T) {
	root := t.TempDir()
	p, err := OpenProfiles(root)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(root, "mocks"))
	if err != nil || !info.IsDir() {
		t.Fatalf("dir: %v", err)
	}
	if info.Mode().Perm() != 0o700 {
		t.Fatalf("mode %o", info.Mode().Perm())
	}
	if p.Dir() != filepath.Join(root, "mocks") {
		t.Fatalf("Dir() = %q", p.Dir())
	}
}

func TestProfiles(t *testing.T) {
	p, err := OpenProfiles(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Create("本地"); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(p.Dir(), "本地.mock")
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("file: %v", err)
	}
	if err := os.WriteFile(filepath.Join(p.Dir(), ".keep.mock"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := p.List()
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, []string{"本地"}) {
		t.Fatalf("list: %v", got)
	}
	if err := p.Write("本地", []byte("rule")); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o644 {
		t.Fatalf("mode %o", info.Mode().Perm())
	}
	data, err := p.Read("本地")
	if err != nil || string(data) != "rule" {
		t.Fatalf("%q %v", data, err)
	}
	if err := p.Create("本地"); !errors.Is(err, ErrExists) || err.Error() != "profile already exists" {
		t.Fatalf("exists: %v", err)
	}
	if err := p.Create("../x"); !errors.Is(err, ErrInvalidName) || err.Error() != "invalid profile name" {
		t.Fatalf("invalid: %v", err)
	}
	if err := p.Rename("本地", "预发"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("old file: %v", err)
	}
	renamed := filepath.Join(p.Dir(), "预发.mock")
	renamedData, err := os.ReadFile(renamed)
	if err != nil || string(renamedData) != "rule" {
		t.Fatalf("renamed: %q %v", renamedData, err)
	}
	if err := p.Delete("预发"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(renamed); !os.IsNotExist(err) {
		t.Fatalf("deleted: %v", err)
	}
	if _, err := p.Read("预发"); !errors.Is(err, ErrNotFound) || err.Error() != "profile not found" {
		t.Fatalf("missing: %v", err)
	}
}
