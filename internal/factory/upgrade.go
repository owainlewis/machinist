package factory

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	machinistexamples "github.com/owainlewis/machinist/examples"
	"github.com/owainlewis/machinist/internal/config"
	"go.yaml.in/yaml/v3"
)

// ManifestName is the hash manifest stored inside the factory directory,
// recording the SHA-256 of each shipped file as last installed or upgraded.
const ManifestName = "manifest.yaml"

const manifestHeader = "# Written by machinist init and machinist factory upgrade.\n" +
	"# Hashes of shipped factory files as last installed, used to tell edited files from out-of-date ones.\n"

// FileStatus describes how one installed factory file compares to the binary's
// shipped copy and the manifest from when it was installed.
type FileStatus string

const (
	// FileCurrent matches the binary's shipped file.
	FileCurrent FileStatus = "current"
	// FileCustomized was edited by the team on top of the current shipped
	// version (the manifest already matches the binary's shipped copy).
	FileCustomized FileStatus = "customized"
	// FileOutdated matches the older shipped hash in the manifest (unedited).
	FileOutdated FileStatus = "outdated"
	// FileEdited differs from both the binary's shipped copy and the manifest
	// (or has no manifest entry), so upgrading would overwrite local edits.
	FileEdited FileStatus = "edited"
	// FileMissing is a shipped file that does not exist in the factory.
	FileMissing FileStatus = "missing"
)

// FileUpdate describes one shipped factory file that needs attention.
type FileUpdate struct {
	Path   string     `json:"path"`
	Status FileStatus `json:"status"`
}

// Manifest records the hash of each shipped file as last installed.
type Manifest struct {
	Files map[string]string `yaml:"files"`
}

// UpgradeAction is what Upgrade did to one shipped file.
type UpgradeAction string

const (
	ActionUpdated UpgradeAction = "updated"
	ActionCreated UpgradeAction = "created"
	ActionSkipped UpgradeAction = "skipped"
)

// UpgradeEntry reports the result of upgrading one shipped factory file.
type UpgradeEntry struct {
	Path   string
	Status FileStatus
	Action UpgradeAction
	// Diff is the unified diff from the installed file to the shipped file
	// when Action is ActionSkipped.
	Diff string
}

// UpgradeResult summarizes one run of Upgrade.
type UpgradeResult struct {
	Entries         []UpgradeEntry
	ManifestUpdated bool
}

// Shipped returns the starter factory files embedded in this Machinist binary.
// Starter pipeline files are exposed under pipelines/ even while the embedded
// source directory still lives at examples/factory/presets/.
func Shipped() fs.FS {
	sub, err := fs.Sub(machinistexamples.Files, "factory")
	if err != nil {
		panic(err)
	}
	if _, err := fs.Stat(sub, "pipelines"); errors.Is(err, fs.ErrNotExist) {
		if _, presetErr := fs.Stat(sub, "presets"); presetErr == nil {
			return canonicalShippedFS{base: sub}
		}
	}
	return sub
}

type canonicalShippedFS struct {
	base fs.FS
}

func (c canonicalShippedFS) toUnderlying(name string) (string, error) {
	if name == "presets" || strings.HasPrefix(name, "presets/") {
		return "", fs.ErrNotExist
	}
	if name == "pipelines" {
		return "presets", nil
	}
	if rest, ok := strings.CutPrefix(name, "pipelines/"); ok {
		return "presets/" + rest, nil
	}
	return name, nil
}

func (c canonicalShippedFS) Open(name string) (fs.File, error) {
	mapped, err := c.toUnderlying(name)
	if err != nil {
		return nil, &fs.PathError{Op: "open", Path: name, Err: err}
	}
	file, err := c.base.Open(mapped)
	if err != nil {
		return nil, err
	}
	if name == "." {
		if dir, ok := file.(fs.ReadDirFile); ok {
			return &renamedRootDir{ReadDirFile: dir}, nil
		}
	}
	if name == "pipelines" {
		if dir, ok := file.(fs.ReadDirFile); ok {
			return &renamedDirFile{ReadDirFile: dir, name: "pipelines"}, nil
		}
	}
	return file, nil
}

func (c canonicalShippedFS) ReadDir(name string) ([]fs.DirEntry, error) {
	mapped, err := c.toUnderlying(name)
	if err != nil {
		return nil, &fs.PathError{Op: "readdir", Path: name, Err: err}
	}
	entries, err := fs.ReadDir(c.base, mapped)
	if err != nil {
		return nil, err
	}
	if name == "." {
		return remapRootEntries(entries), nil
	}
	return entries, nil
}

func (c canonicalShippedFS) ReadFile(name string) ([]byte, error) {
	mapped, err := c.toUnderlying(name)
	if err != nil {
		return nil, &fs.PathError{Op: "read", Path: name, Err: err}
	}
	return fs.ReadFile(c.base, mapped)
}

func (c canonicalShippedFS) Stat(name string) (fs.FileInfo, error) {
	mapped, err := c.toUnderlying(name)
	if err != nil {
		return nil, &fs.PathError{Op: "stat", Path: name, Err: err}
	}
	info, err := fs.Stat(c.base, mapped)
	if err != nil {
		return nil, err
	}
	if name == "pipelines" {
		return renamedFileInfo{FileInfo: info, name: "pipelines"}, nil
	}
	return info, nil
}

type renamedRootDir struct {
	fs.ReadDirFile
	entries []fs.DirEntry
	offset  int
}

func (d *renamedRootDir) ReadDir(n int) ([]fs.DirEntry, error) {
	if d.entries == nil {
		all, err := d.ReadDirFile.ReadDir(-1)
		if err != nil {
			return nil, err
		}
		d.entries = remapRootEntries(all)
	}
	if n <= 0 {
		rem := d.entries[d.offset:]
		d.offset = len(d.entries)
		return rem, nil
	}
	if d.offset >= len(d.entries) {
		return nil, io.EOF
	}
	end := min(d.offset+n, len(d.entries))
	out := d.entries[d.offset:end]
	d.offset = end
	return out, nil
}

type renamedDirFile struct {
	fs.ReadDirFile
	name string
}

func (d *renamedDirFile) Stat() (fs.FileInfo, error) {
	info, err := d.ReadDirFile.Stat()
	if err != nil {
		return nil, err
	}
	return renamedFileInfo{FileInfo: info, name: d.name}, nil
}

type renamedDirEntry struct {
	fs.DirEntry
	name string
}

func (e renamedDirEntry) Name() string { return e.name }

func (e renamedDirEntry) Info() (fs.FileInfo, error) {
	info, err := e.DirEntry.Info()
	if err != nil {
		return nil, err
	}
	return renamedFileInfo{FileInfo: info, name: e.name}, nil
}

type renamedFileInfo struct {
	fs.FileInfo
	name string
}

func (i renamedFileInfo) Name() string { return i.name }

func remapRootEntries(entries []fs.DirEntry) []fs.DirEntry {
	out := make([]fs.DirEntry, len(entries))
	for i, entry := range entries {
		if entry.Name() == "presets" {
			out[i] = renamedDirEntry{DirEntry: entry, name: "pipelines"}
		} else {
			out[i] = entry
		}
	}
	slices.SortFunc(out, func(a, b fs.DirEntry) int {
		return strings.Compare(a.Name(), b.Name())
	})
	return out
}

func pipelinePathAlias(rel string) (string, bool) {
	if rest, ok := strings.CutPrefix(rel, "pipelines/"); ok {
		return "presets/" + rest, true
	}
	if rest, ok := strings.CutPrefix(rel, "presets/"); ok {
		return "pipelines/" + rest, true
	}
	return "", false
}

// resolveInstalledShippedFile locates the installed path for a shipped file,
// checking its pipelines/ <-> presets/ alias when the primary path does not
// exist on disk so existing factory/presets/ installations continue to check
// and upgrade seamlessly.
func resolveInstalledShippedFile(directory, rel string, manifest Manifest) (string, string, error) {
	target := filepath.Join(directory, filepath.FromSlash(rel))
	if _, err := os.Lstat(target); err == nil {
		recorded := manifest.Files[rel]
		if recorded == "" {
			if alt, ok := pipelinePathAlias(rel); ok {
				recorded = manifest.Files[alt]
			}
		}
		return rel, recorded, nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return "", "", fmt.Errorf("inspect %s: %w", rel, err)
	}
	if alt, ok := pipelinePathAlias(rel); ok {
		altTarget := filepath.Join(directory, filepath.FromSlash(alt))
		if _, err := os.Lstat(altTarget); err == nil {
			recorded := manifest.Files[alt]
			if recorded == "" {
				recorded = manifest.Files[rel]
			}
			return alt, recorded, nil
		} else if !errors.Is(err, fs.ErrNotExist) {
			return "", "", fmt.Errorf("inspect %s: %w", alt, err)
		}
	}
	recorded := manifest.Files[rel]
	if recorded == "" {
		if alt, ok := pipelinePathAlias(rel); ok {
			recorded = manifest.Files[alt]
		}
	}
	return rel, recorded, nil
}

// HashBytes returns the manifest digest format for a file body.
func HashBytes(body []byte) string {
	sum := sha256.Sum256(body)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// LoadManifest reads <directory>/manifest.yaml. A missing manifest is not an
// error and returns an empty manifest with exists == false.
func LoadManifest(directory string) (Manifest, bool, error) {
	path := filepath.Join(directory, ManifestName)
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return Manifest{Files: map[string]string{}}, false, nil
	}
	if err != nil {
		return Manifest{}, false, fmt.Errorf("inspect %s: %w", ManifestName, err)
	}
	if !info.Mode().IsRegular() {
		return Manifest{}, false, fmt.Errorf("%s already exists and is not a regular file", ManifestName)
	}
	if info.Size() > maxFileBytes {
		return Manifest{}, false, fmt.Errorf("%s exceeds %d bytes", ManifestName, maxFileBytes)
	}
	body, err := os.ReadFile(path)
	if err != nil {
		return Manifest{}, false, fmt.Errorf("read %s: %w", ManifestName, err)
	}
	var manifest Manifest
	if err := config.DecodeStrict(path, body, &manifest); err != nil {
		return Manifest{}, false, err
	}
	if manifest.Files == nil {
		manifest.Files = map[string]string{}
	}
	return manifest, true, nil
}

// WriteManifest writes <directory>/manifest.yaml atomically.
func WriteManifest(directory string, manifest Manifest) error {
	path := filepath.Join(directory, ManifestName)
	if info, err := os.Lstat(path); err == nil {
		if !info.Mode().IsRegular() {
			return fmt.Errorf("%s already exists and is not a regular file", ManifestName)
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("inspect %s: %w", ManifestName, err)
	}
	if manifest.Files == nil {
		manifest.Files = map[string]string{}
	}
	encoded, err := yaml.Marshal(manifest)
	if err != nil {
		return fmt.Errorf("encode %s: %w", ManifestName, err)
	}
	body := append([]byte(manifestHeader), encoded...)
	return writeFileAtomic(path, body, 0o600)
}

// InitManifest records hashes for shipped files in directory that currently
// match the binary's shipped copy, without replacing entries already recorded
// in manifest.yaml. It returns true when manifest.yaml was created or updated.
func InitManifest(directory string) (bool, error) {
	return InitManifestAgainst(directory, Shipped())
}

// InitManifestAgainst is InitManifest with an explicit shipped filesystem.
func InitManifestAgainst(directory string, shipped fs.FS) (bool, error) {
	manifest, exists, err := LoadManifest(directory)
	if err != nil {
		return false, err
	}
	files, err := readShippedFiles(shipped)
	if err != nil {
		return false, err
	}
	changed := !exists
	for _, rel := range slices.Sorted(maps.Keys(files)) {
		installedRel, _, err := resolveInstalledShippedFile(directory, rel, manifest)
		if err != nil {
			return false, err
		}
		if _, already := manifest.Files[installedRel]; already {
			continue
		}
		if alt, ok := pipelinePathAlias(installedRel); ok {
			if _, already := manifest.Files[alt]; already {
				continue
			}
		}
		target := filepath.Join(directory, filepath.FromSlash(installedRel))
		info, err := os.Lstat(target)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return false, fmt.Errorf("inspect %s: %w", installedRel, err)
		}
		if !info.Mode().IsRegular() {
			return false, fmt.Errorf("%s is not a regular file", installedRel)
		}
		body, err := os.ReadFile(target)
		if err != nil {
			return false, fmt.Errorf("read %s: %w", installedRel, err)
		}
		shippedHash := HashBytes(files[rel])
		if HashBytes(body) == shippedHash {
			manifest.Files[installedRel] = shippedHash
			changed = true
		}
	}
	if !changed {
		return false, nil
	}
	if err := WriteManifest(directory, manifest); err != nil {
		return false, err
	}
	return true, nil
}

// Check compares directory against the binary's shipped factory files and
// returns every file that is outdated, edited against an older shipped version,
// or missing, sorted by path.
func Check(directory string) ([]FileUpdate, error) {
	return CheckAgainst(directory, Shipped())
}

// CheckAgainst compares directory against an explicit shipped filesystem.
func CheckAgainst(directory string, shipped fs.FS) ([]FileUpdate, error) {
	manifest, _, err := LoadManifest(directory)
	if err != nil {
		return nil, err
	}
	files, err := readShippedFiles(shipped)
	if err != nil {
		return nil, err
	}
	var updates []FileUpdate
	for _, rel := range slices.Sorted(maps.Keys(files)) {
		installedRel, recorded, err := resolveInstalledShippedFile(directory, rel, manifest)
		if err != nil {
			return nil, err
		}
		status, _, err := classifyFile(directory, installedRel, files[rel], recorded)
		if err != nil {
			return nil, err
		}
		switch status {
		case FileOutdated, FileEdited, FileMissing:
			updates = append(updates, FileUpdate{Path: installedRel, Status: status})
		}
	}
	slices.SortFunc(updates, func(a, b FileUpdate) int {
		return strings.Compare(a.Path, b.Path)
	})
	return updates, nil
}

// Upgrade updates unedited outdated files and creates missing shipped files in
// directory. Edited files are never overwritten unless force is true; when
// skipped, their entry includes a unified diff against the shipped file.
func Upgrade(directory string, force bool) (UpgradeResult, error) {
	return UpgradeAgainst(directory, Shipped(), force)
}

// UpgradeAgainst performs Upgrade against an explicit shipped filesystem.
func UpgradeAgainst(directory string, shipped fs.FS, force bool) (UpgradeResult, error) {
	info, err := os.Lstat(directory)
	if err != nil {
		return UpgradeResult{}, fmt.Errorf("inspect factory directory %s: %w", directory, err)
	}
	if !info.IsDir() {
		return UpgradeResult{}, fmt.Errorf("factory %s is not a directory", directory)
	}
	manifest, exists, err := LoadManifest(directory)
	if err != nil {
		return UpgradeResult{}, err
	}
	files, err := readShippedFiles(shipped)
	if err != nil {
		return UpgradeResult{}, err
	}

	next := Manifest{Files: make(map[string]string, len(files))}
	activeKeys := make(map[string]bool, len(files))
	dirty := false
	var result UpgradeResult

	for _, rel := range slices.Sorted(maps.Keys(files)) {
		shippedBody := files[rel]
		shippedHash := HashBytes(shippedBody)
		installedRel, recorded, err := resolveInstalledShippedFile(directory, rel, manifest)
		if err != nil {
			return UpgradeResult{}, err
		}
		activeKeys[installedRel] = true
		status, diskBody, err := classifyFile(directory, installedRel, shippedBody, recorded)
		if err != nil {
			return UpgradeResult{}, err
		}
		target := filepath.Join(directory, filepath.FromSlash(installedRel))

		switch status {
		case FileCurrent:
			next.Files[installedRel] = shippedHash
			if manifest.Files[installedRel] != shippedHash {
				dirty = true
			}
		case FileCustomized:
			next.Files[installedRel] = shippedHash
			if manifest.Files[installedRel] != shippedHash {
				dirty = true
			}
		case FileOutdated:
			if err := writeShippedFile(target, installedRel, shippedBody); err != nil {
				return UpgradeResult{}, err
			}
			next.Files[installedRel] = shippedHash
			dirty = true
			result.Entries = append(result.Entries, UpgradeEntry{
				Path:   installedRel,
				Status: status,
				Action: ActionUpdated,
			})
		case FileMissing:
			if err := writeShippedFile(target, installedRel, shippedBody); err != nil {
				return UpgradeResult{}, err
			}
			next.Files[installedRel] = shippedHash
			dirty = true
			result.Entries = append(result.Entries, UpgradeEntry{
				Path:   installedRel,
				Status: status,
				Action: ActionCreated,
			})
		case FileEdited:
			if force {
				if err := writeShippedFile(target, installedRel, shippedBody); err != nil {
					return UpgradeResult{}, err
				}
				next.Files[installedRel] = shippedHash
				dirty = true
				result.Entries = append(result.Entries, UpgradeEntry{
					Path:   installedRel,
					Status: status,
					Action: ActionUpdated,
				})
			} else {
				if recorded != "" {
					next.Files[installedRel] = recorded
					if manifest.Files[installedRel] != recorded {
						dirty = true
					}
				}
				result.Entries = append(result.Entries, UpgradeEntry{
					Path:   installedRel,
					Status: status,
					Action: ActionSkipped,
					Diff:   UnifiedDiff(installedRel+" (installed)", installedRel+" (shipped)", string(diskBody), string(shippedBody)),
				})
			}
		}
	}

	slices.SortFunc(result.Entries, func(a, b UpgradeEntry) int {
		return strings.Compare(a.Path, b.Path)
	})

	// Prune any manifest keys for files no longer shipped.
	for rel := range manifest.Files {
		if !activeKeys[rel] {
			dirty = true
			break
		}
	}

	if (dirty || !exists) && len(next.Files) > 0 {
		if err := WriteManifest(directory, next); err != nil {
			return UpgradeResult{}, err
		}
		result.ManifestUpdated = true
	}
	return result, nil
}

// WarningLine formats a single-line warning naming every out-of-date file and
// the command to upgrade them. It returns "" when updates is empty.
func WarningLine(updates []FileUpdate) string {
	if len(updates) == 0 {
		return ""
	}
	names := make([]string, len(updates))
	for i, update := range updates {
		switch update.Status {
		case FileEdited:
			names[i] = update.Path + " (edited)"
		case FileMissing:
			names[i] = update.Path + " (missing)"
		default:
			names[i] = update.Path
		}
	}
	noun := "factory files are"
	if len(updates) == 1 {
		noun = "factory file is"
	}
	return fmt.Sprintf("%s out of date (%s); run machinist factory upgrade", noun, strings.Join(names, ", "))
}

func classifyFile(directory, rel string, shippedBody []byte, manifestHash string) (FileStatus, []byte, error) {
	target := filepath.Join(directory, filepath.FromSlash(rel))
	info, err := os.Lstat(target)
	if errors.Is(err, fs.ErrNotExist) {
		return FileMissing, nil, nil
	}
	if err != nil {
		return "", nil, fmt.Errorf("inspect %s: %w", rel, err)
	}
	if !info.Mode().IsRegular() {
		return "", nil, fmt.Errorf("%s is not a regular file", rel)
	}
	diskBody, err := os.ReadFile(target)
	if err != nil {
		return "", nil, fmt.Errorf("read %s: %w", rel, err)
	}
	shippedHash := HashBytes(shippedBody)
	diskHash := HashBytes(diskBody)
	switch {
	case diskHash == shippedHash:
		return FileCurrent, diskBody, nil
	case manifestHash != "" && manifestHash == shippedHash:
		return FileCustomized, diskBody, nil
	case manifestHash != "" && diskHash == manifestHash:
		return FileOutdated, diskBody, nil
	default:
		return FileEdited, diskBody, nil
	}
}

func readShippedFiles(shipped fs.FS) (map[string][]byte, error) {
	files := map[string][]byte{}
	err := fs.WalkDir(shipped, ".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() || path == ManifestName {
			return nil
		}
		body, err := fs.ReadFile(shipped, path)
		if err != nil {
			return fmt.Errorf("read shipped %s: %w", path, err)
		}
		files[path] = body
		return nil
	})
	return files, err
}

func writeShippedFile(target, rel string, body []byte) error {
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		return fmt.Errorf("create directory for %s: %w", rel, err)
	}
	mode := fs.FileMode(0o600)
	if strings.HasPrefix(rel, "scripts/") {
		mode = 0o700
	}
	return writeFileAtomic(target, body, mode)
}

func writeFileAtomic(path string, body []byte, mode fs.FileMode) error {
	temp, err := os.CreateTemp(filepath.Dir(path), ".machinist-tmp-*")
	if err != nil {
		return fmt.Errorf("create temp file for %s: %w", path, err)
	}
	tempPath := temp.Name()
	cleanup := func() {
		_ = temp.Close()
		_ = os.Remove(tempPath)
	}
	if _, err := temp.Write(body); err != nil {
		cleanup()
		return fmt.Errorf("write %s: %w", path, err)
	}
	if err := temp.Chmod(mode); err != nil {
		cleanup()
		return fmt.Errorf("chmod %s: %w", path, err)
	}
	if err := temp.Close(); err != nil {
		_ = os.Remove(tempPath)
		return fmt.Errorf("close %s: %w", path, err)
	}
	if err := os.Rename(tempPath, path); err != nil {
		_ = os.Remove(tempPath)
		return fmt.Errorf("replace %s: %w", path, err)
	}
	return nil
}
