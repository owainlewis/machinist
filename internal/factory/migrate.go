package factory

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"

	"github.com/owainlewis/machinist/internal/harness"
	"go.yaml.in/yaml/v3"
)

// MigrationBackupDir is the default directory name inside a factory directory
// where Migrate preserves original pipeline files and manifest.yaml outside
// factory discovery.
const MigrationBackupDir = ".migration-backup"

const generatedFactoryHeader = "# Every pipeline in this factory lives in this file."

var discoveredFactorySubdirs = []string{
	"pipelines",
	"presets",
	"agents",
	"prompts",
	"scripts",
	"automations",
	"scorers",
}

// MigrateOptions configures Migrate.
type MigrateOptions struct {
	// Apply switches the factory on disk when true. When false, Migrate
	// previews and verifies the conversion without writing any files.
	Apply bool
	// BackupDir overrides where original pipeline files and manifest.yaml are
	// preserved outside discovery. Defaults to <factory>/.migration-backup.
	BackupDir string
	// Shipped overrides the shipped starter factory filesystem used for
	// upgrade-tracking checks. Nil uses Shipped().
	Shipped fs.FS
	// Validate optionally checks the migrated factory (for example against
	// config.yaml default_pipeline and github.repositories) before any files
	// are modified and again after applying.
	Validate func(*Factory) error
}

// MigrateResult describes the outcome of a preview or applied migration.
type MigrateResult struct {
	AlreadyConsolidated    bool
	Applied                bool
	FactoryDir             string
	FactoryFile            string
	BackupDir              string
	BackupExists           bool
	SourceFiles            []string
	Pipelines              []string
	ProposedYAML           []byte
	ManifestExisted        bool
	ManifestUpdated        bool
	ManifestRemovedKeys    []string
	ManifestFactoryTracked bool
	RestoreCommands        []string
	Loaded                 *Factory
}

type migrateHooks struct {
	beforeBackupRename  func(stageDir, backupDir string) error
	beforeFactoryWrite  func(factoryPath string) error
	beforeRemoveSource  func(index int, relPath string) error
	beforeManifestWrite func(manifestPath string) error
}

type sourcePipelineFile struct {
	name     string
	subdir   string
	relPath  string
	fullPath string
	mode     fs.FileMode
	body     []byte
	doc      *yaml.Node
}

// Migrate converts a directory-based factory (pipelines/ and/or presets/) into
// a consolidated factory.yaml. By default (Apply == false) it previews the
// conversion and verifies behavioral equivalence without modifying any files.
// When Apply == true it preserves all original pipeline files and manifest.yaml
// outside discovery before switching, and validates the migrated factory.
func Migrate(directory string, opts MigrateOptions) (MigrateResult, error) {
	return migrateWithHooks(directory, opts, migrateHooks{})
}

func migrateWithHooks(directory string, opts MigrateOptions, hooks migrateHooks) (MigrateResult, error) {
	info, err := os.Lstat(directory)
	if err != nil {
		return MigrateResult{}, fmt.Errorf("inspect factory directory %s: %w", directory, err)
	}
	if !info.IsDir() {
		return MigrateResult{}, fmt.Errorf("factory %s is not a directory", directory)
	}

	shipped := opts.Shipped
	if shipped == nil {
		shipped = Shipped()
	}

	backupDir, err := resolveBackupDir(directory, opts.BackupDir)
	if err != nil {
		return MigrateResult{}, err
	}

	layout, dirFiles, layoutErr := detectPipelineLayout(directory)
	if layoutErr != nil {
		if recoveredErr := detectInterruptedMigrationError(directory, backupDir, layoutErr); recoveredErr != nil {
			return MigrateResult{}, recoveredErr
		}
		return MigrateResult{}, layoutErr
	}

	switch layout {
	case LayoutConsolidated:
		return handleAlreadyConsolidated(directory, backupDir, opts.Validate)
	case LayoutNone:
		return MigrateResult{}, fmt.Errorf("factory %s has no directory pipeline files in pipelines/ or presets/ to migrate", directory)
	}

	// Refuse to overwrite an existing backup path before making any changes.
	if _, err := os.Lstat(backupDir); err == nil {
		return MigrateResult{}, fmt.Errorf(
			"backup path %s already exists; originals in %s were not modified. Inspect or remove %s, or pass --backup-dir with a new path",
			backupDir, directory, backupDir,
		)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return MigrateResult{}, fmt.Errorf("inspect backup path %s: %w", backupDir, err)
	}

	// Reject non-directory (for example symlinked) pipelines/ or presets/ directories
	// before reading or deleting anything.
	for _, subdir := range []string{"pipelines", "presets"} {
		subPath := filepath.Join(directory, subdir)
		subInfo, err := os.Lstat(subPath)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return MigrateResult{}, fmt.Errorf("inspect %s directory: %w", subdir, err)
		}
		if !subInfo.IsDir() {
			return MigrateResult{}, fmt.Errorf("%s in %s is not a real directory; replace symlinks with a directory before migrating", subdir, directory)
		}
	}

	// Load the original directory factory using the exact runtime loader.
	original, err := Load(directory)
	if err != nil {
		return MigrateResult{}, fmt.Errorf("load original factory %s: %w", directory, err)
	}

	// Read and strictly validate each source pipeline file AST.
	sources, err := readSourcePipelineFiles(directory, dirFiles)
	if err != nil {
		return MigrateResult{}, err
	}
	if len(sources) == 0 {
		return MigrateResult{}, fmt.Errorf("factory %s has no pipeline files to migrate", directory)
	}

	manifest, manifestExisted, err := LoadManifest(directory)
	if err != nil {
		return MigrateResult{}, fmt.Errorf("load %s: %w", ManifestName, err)
	}
	var originalManifestBytes []byte
	if manifestExisted {
		originalManifestBytes, err = os.ReadFile(filepath.Join(directory, ManifestName))
		if err != nil {
			return MigrateResult{}, fmt.Errorf("read %s: %w", ManifestName, err)
		}
	}

	proposedYAML, orderedNames, err := buildConsolidatedYAML(sources, shipped)
	if err != nil {
		return MigrateResult{}, err
	}

	// Verify behavioral equivalence before touching any file on disk.
	verified, err := verifyConsolidatedEquivalence(directory, original, proposedYAML)
	if err != nil {
		return MigrateResult{}, err
	}
	if opts.Validate != nil {
		if err := opts.Validate(verified); err != nil {
			return MigrateResult{}, err
		}
	}

	nextManifest, manifestChanged, removedKeys, factoryTracked, err := planMigratedManifest(
		directory, sources, manifest, manifestExisted, proposedYAML, shipped,
	)
	if err != nil {
		return MigrateResult{}, err
	}

	hasPipelinesDir := false
	hasPresetsDir := false
	sourceRelPaths := make([]string, len(sources))
	for i, src := range sources {
		sourceRelPaths[i] = src.relPath
		switch src.subdir {
		case "pipelines":
			hasPipelinesDir = true
		case "presets":
			hasPresetsDir = true
		}
	}
	sort.Strings(sourceRelPaths)

	restoreCmds := formatRestoreCommands(directory, backupDir, hasPipelinesDir, hasPresetsDir, manifestExisted)

	result := MigrateResult{
		FactoryDir:             directory,
		FactoryFile:            filepath.Join(directory, FactoryFileName),
		BackupDir:              backupDir,
		SourceFiles:            sourceRelPaths,
		Pipelines:              orderedNames,
		ProposedYAML:           proposedYAML,
		ManifestExisted:        manifestExisted,
		ManifestUpdated:        manifestChanged,
		ManifestRemovedKeys:    removedKeys,
		ManifestFactoryTracked: factoryTracked,
		RestoreCommands:        restoreCmds,
		Loaded:                 verified,
	}

	if !opts.Apply {
		return result, nil
	}

	// Phase 1: Stage complete backup outside discovery and rename atomically.
	if err := writeMigrationBackup(backupDir, sources, manifestExisted, originalManifestBytes, restoreCmds, hooks); err != nil {
		return MigrateResult{}, err
	}

	// Phase 2: Write factory.yaml atomically.
	factoryPath := filepath.Join(directory, FactoryFileName)
	if hooks.beforeFactoryWrite != nil {
		if err := hooks.beforeFactoryWrite(factoryPath); err != nil {
			return MigrateResult{}, fmt.Errorf(
				"write %s failed (%w); original pipeline files are untouched and backed up in %s. To clean up before retrying, remove %s",
				FactoryFileName, err, backupDir, backupDir,
			)
		}
	}
	if err := writeFileAtomic(factoryPath, proposedYAML, 0o600); err != nil {
		return MigrateResult{}, fmt.Errorf(
			"write %s failed (%w); original pipeline files are untouched and backed up in %s. To clean up before retrying, remove %s",
			FactoryFileName, err, backupDir, backupDir,
		)
	}

	// Phase 3: Remove original pipeline files from discovery and prune empty dirs.
	for i, src := range sources {
		if hooks.beforeRemoveSource != nil {
			if err := hooks.beforeRemoveSource(i, src.relPath); err != nil {
				return MigrateResult{}, formatInterruptedApplyError(
					fmt.Sprintf("remove original %s: %v", src.relPath, err),
					backupDir,
					restoreCmds,
				)
			}
		}
		if err := os.Remove(src.fullPath); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return MigrateResult{}, formatInterruptedApplyError(
				fmt.Sprintf("remove original %s: %v", src.relPath, err),
				backupDir,
				restoreCmds,
			)
		}
	}
	for _, subdir := range []string{"pipelines", "presets"} {
		removeDirIfEmpty(filepath.Join(directory, subdir))
	}

	// Phase 4: Update manifest.yaml atomically if it existed and changed.
	if manifestExisted && manifestChanged {
		manifestPath := filepath.Join(directory, ManifestName)
		if hooks.beforeManifestWrite != nil {
			if err := hooks.beforeManifestWrite(manifestPath); err != nil {
				return MigrateResult{}, formatInterruptedApplyError(
					fmt.Sprintf("update %s: %v", ManifestName, err),
					backupDir,
					restoreCmds,
				)
			}
		}
		if err := WriteManifest(directory, nextManifest); err != nil {
			return MigrateResult{}, formatInterruptedApplyError(
				fmt.Sprintf("update %s: %v", ManifestName, err),
				backupDir,
				restoreCmds,
			)
		}
	}

	// Post-apply validation on the real migrated directory on disk.
	finalLoaded, err := Load(directory)
	if err != nil {
		return MigrateResult{}, formatInterruptedApplyError(
			fmt.Sprintf("validate migrated factory %s: %v", directory, err),
			backupDir,
			restoreCmds,
		)
	}
	if err := compareFactoriesEquivalent(original, finalLoaded); err != nil {
		return MigrateResult{}, formatInterruptedApplyError(
			fmt.Sprintf("post-migration equivalence check failed: %v", err),
			backupDir,
			restoreCmds,
		)
	}
	if opts.Validate != nil {
		if err := opts.Validate(finalLoaded); err != nil {
			return MigrateResult{}, formatInterruptedApplyError(
				fmt.Sprintf("validate migrated factory %s: %v", directory, err),
				backupDir,
				restoreCmds,
			)
		}
	}

	result.Applied = true
	result.BackupExists = true
	result.Loaded = finalLoaded
	return result, nil
}

func handleAlreadyConsolidated(directory, backupDir string, validate func(*Factory) error) (MigrateResult, error) {
	loaded, err := Load(directory)
	if err != nil {
		return MigrateResult{}, fmt.Errorf("factory %s already has %s, but it is invalid: %w", directory, FactoryFileName, err)
	}
	if validate != nil {
		if err := validate(loaded); err != nil {
			return MigrateResult{}, err
		}
	}
	isBackup, hasPipelines, hasPresets, hasManifest := inspectMigrationBackup(backupDir)
	if isBackup {
		manifest, exists, err := LoadManifest(directory)
		if err == nil && exists && manifestTracksDirectoryPipeline(manifest) {
			restoreCmds := formatRestoreCommands(directory, backupDir, hasPipelines, hasPresets, hasManifest)
			return MigrateResult{}, fmt.Errorf(
				"previous migration appears interrupted before %s was updated (it still tracks directory pipelines); originals are preserved in %s. To restore the original directory layout, run:\n  %s",
				ManifestName,
				backupDir,
				strings.Join(restoreCmds, "\n  "),
			)
		}
	}
	names := slices.Sorted(maps.Keys(loaded.Presets))
	res := MigrateResult{
		AlreadyConsolidated: true,
		FactoryDir:          directory,
		FactoryFile:         filepath.Join(directory, FactoryFileName),
		BackupDir:           backupDir,
		Pipelines:           names,
		Loaded:              loaded,
	}
	if isBackup {
		res.BackupExists = true
		res.RestoreCommands = formatRestoreCommands(directory, backupDir, hasPipelines, hasPresets, hasManifest)
	}
	return res, nil
}

func detectInterruptedMigrationError(directory, backupDir string, layoutErr error) error {
	isBackup, hasPipelines, hasPresets, hasManifest := inspectMigrationBackup(backupDir)
	if !isBackup {
		return nil
	}
	factoryPath := filepath.Join(directory, FactoryFileName)
	factoryInfo, err := os.Lstat(factoryPath)
	if err != nil || !factoryInfo.Mode().IsRegular() {
		return nil
	}
	restoreCmds := formatRestoreCommands(directory, backupDir, hasPipelines, hasPresets, hasManifest)
	return fmt.Errorf(
		"previous migration appears interrupted (%v); originals are preserved in %s. To restore the original directory layout, run:\n  %s",
		layoutErr,
		backupDir,
		strings.Join(restoreCmds, "\n  "),
	)
}

func inspectMigrationBackup(backupDir string) (isBackup, hasPipelines, hasPresets, hasManifest bool) {
	info, err := os.Lstat(backupDir)
	if err != nil || !info.IsDir() {
		return false, false, false, false
	}
	hasPipelines = dirExists(filepath.Join(backupDir, "pipelines"))
	hasPresets = dirExists(filepath.Join(backupDir, "presets"))
	hasManifest = fileExists(filepath.Join(backupDir, ManifestName))
	hasNote := fileExists(filepath.Join(backupDir, "RESTORE.txt"))
	isBackup = hasNote && (hasPipelines || hasPresets)
	return isBackup, hasPipelines, hasPresets, hasManifest
}

func formatInterruptedApplyError(cause, backupDir string, restoreCmds []string) error {
	return fmt.Errorf(
		"migration interrupted (%s); original files are preserved in %s. To restore the original directory layout, run:\n  %s",
		cause,
		backupDir,
		strings.Join(restoreCmds, "\n  "),
	)
}

func resolveBackupDir(directory, requested string) (string, error) {
	backupDir := strings.TrimSpace(requested)
	if backupDir == "" {
		backupDir = filepath.Join(directory, MigrationBackupDir)
	} else {
		backupDir = filepath.Clean(backupDir)
	}

	absFactory, err := filepath.Abs(directory)
	if err != nil {
		return "", fmt.Errorf("resolve factory directory %s: %w", directory, err)
	}
	if resolved, err := filepath.EvalSymlinks(absFactory); err == nil {
		absFactory = resolved
	}
	absBackup, err := filepath.Abs(backupDir)
	if err != nil {
		return "", fmt.Errorf("resolve backup directory %s: %w", backupDir, err)
	}
	// Resolve existing parent symlinks on absBackup (for example /var -> /private/var on macOS).
	absBackup = resolveExistingAncestors(absBackup)

	if absBackup == absFactory {
		return "", fmt.Errorf("backup directory %s must not be the factory directory itself", backupDir)
	}
	for _, reserved := range []string{FactoryFileName, ManifestName} {
		if absBackup == filepath.Join(absFactory, reserved) {
			return "", fmt.Errorf("backup directory %s conflicts with %s inside the factory directory", backupDir, reserved)
		}
	}
	for _, subdir := range discoveredFactorySubdirs {
		subAbs := filepath.Join(absFactory, subdir)
		if pathWithinOrEqual(absBackup, subAbs) {
			return "", fmt.Errorf("backup directory %s must be outside discovered factory directory %s/", backupDir, subdir)
		}
	}
	return backupDir, nil
}

func resolveExistingAncestors(path string) string {
	cur := filepath.Clean(path)
	var tail []string
	for {
		if resolved, err := filepath.EvalSymlinks(cur); err == nil {
			for i := len(tail) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, tail[i])
			}
			return resolved
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return path
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
	}
}

func pathWithinOrEqual(candidate, root string) bool {
	rel, err := filepath.Rel(root, candidate)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

func readSourcePipelineFiles(directory string, dirFiles []string) ([]sourcePipelineFile, error) {
	seen := make(map[string]string, len(dirFiles))
	sources := make([]sourcePipelineFile, 0, len(dirFiles))
	for _, relPath := range dirFiles {
		subdir, base, ok := strings.Cut(relPath, "/")
		if !ok || (subdir != "pipelines" && subdir != "presets") {
			continue
		}
		if filepath.Ext(base) != ".yaml" {
			return nil, fmt.Errorf("unsupported pipeline file %s; only .yaml pipeline files can be migrated", relPath)
		}
		name := strings.TrimSuffix(base, ".yaml")
		if !validName.MatchString(name) {
			return nil, fmt.Errorf("invalid pipeline file name %q in %s", base, subdir)
		}
		if prev, dup := seen[name]; dup {
			return nil, fmt.Errorf("duplicate pipeline %q defined in both %s and %s", name, prev, relPath)
		}
		seen[name] = relPath

		fullPath := filepath.Join(directory, filepath.FromSlash(relPath))
		info, err := os.Lstat(fullPath)
		if err != nil {
			return nil, fmt.Errorf("inspect %s: %w", relPath, err)
		}
		if !info.Mode().IsRegular() || info.Size() > maxFileBytes {
			return nil, fmt.Errorf("%s must be a regular file under 1 MiB", relPath)
		}
		body, err := os.ReadFile(fullPath)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", relPath, err)
		}

		var doc yaml.Node
		decoder := yaml.NewDecoder(bytes.NewReader(body))
		if err := decoder.Decode(&doc); err != nil {
			return nil, fmt.Errorf("parse %s: %w", relPath, err)
		}
		var extra any
		if !errors.Is(decoder.Decode(&extra), io.EOF) {
			return nil, fmt.Errorf("%s: only one YAML document is allowed", relPath)
		}
		if doc.Kind != yaml.DocumentNode || len(doc.Content) == 0 {
			return nil, fmt.Errorf("%s: file is empty", relPath)
		}
		root := resolveYAMLNode(doc.Content[0])
		if root.Kind != yaml.MappingNode {
			return nil, fmt.Errorf("%s: line %d: pipeline file must be a YAML mapping", relPath, root.Line)
		}
		if err := checkDuplicateYAMLKeys(relPath, root, ""); err != nil {
			return nil, err
		}

		sources = append(sources, sourcePipelineFile{
			name:     name,
			subdir:   subdir,
			relPath:  relPath,
			fullPath: fullPath,
			mode:     info.Mode().Perm(),
			body:     body,
			doc:      &doc,
		})
	}
	return sources, nil
}

func buildConsolidatedYAML(sources []sourcePipelineFile, shipped fs.FS) ([]byte, []string, error) {
	ordered := append([]sourcePipelineFile(nil), sources...)
	sort.Slice(ordered, func(i, j int) bool {
		if ordered[i].name == "default" {
			return true
		}
		if ordered[j].name == "default" {
			return false
		}
		return ordered[i].name < ordered[j].name
	})

	orderedNames := make([]string, len(ordered))
	for i, src := range ordered {
		orderedNames[i] = src.name
	}

	// If the factory has only the untouched current shipped default pipeline,
	// emit the exact shipped factory.yaml so upgrade tracking sees FileCurrent.
	if len(ordered) == 1 && ordered[0].name == "default" {
		if shippedBody, ok, err := readShippedFactoryYAML(shipped); err == nil && ok {
			derivedDefault, hasDerived, err := extractDirectoryDefaultPipeline(shippedBody)
			if err == nil && hasDerived && bytes.Equal(ordered[0].body, derivedDefault) && shippedFactoryHasOnlyDefault(shippedBody) {
				return shippedBody, orderedNames, nil
			}
		}
	}

	disambiguateSourceAnchors(ordered)

	pipelinesMap := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	for _, src := range ordered {
		keyNode := &yaml.Node{
			Kind:  yaml.ScalarNode,
			Tag:   "!!str",
			Value: src.name,
		}
		valNode := src.doc.Content[0]
		if src.doc.HeadComment != "" {
			keyNode.HeadComment = joinComments(src.doc.HeadComment, keyNode.HeadComment)
		}
		if src.doc.FootComment != "" {
			valNode.FootComment = joinComments(valNode.FootComment, src.doc.FootComment)
		}
		pipelinesMap.Content = append(pipelinesMap.Content, keyNode, valNode)
	}

	root := &yaml.Node{
		Kind: yaml.MappingNode,
		Tag:  "!!map",
		Content: []*yaml.Node{
			{
				Kind:        yaml.ScalarNode,
				Tag:         "!!str",
				Value:       "schema_version",
				HeadComment: generatedFactoryHeader,
			},
			{
				Kind:  yaml.ScalarNode,
				Tag:   "!!str",
				Value: FactorySchemaVersion,
				Style: yaml.DoubleQuotedStyle,
			},
			{
				Kind:  yaml.ScalarNode,
				Tag:   "!!str",
				Value: "pipelines",
			},
			pipelinesMap,
		},
	}

	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(&yaml.Node{Kind: yaml.DocumentNode, Content: []*yaml.Node{root}}); err != nil {
		_ = enc.Close()
		return nil, nil, fmt.Errorf("encode %s: %w", FactoryFileName, err)
	}
	if err := enc.Close(); err != nil {
		return nil, nil, fmt.Errorf("finish %s: %w", FactoryFileName, err)
	}
	return buf.Bytes(), orderedNames, nil
}

func joinComments(a, b string) string {
	switch {
	case a == "":
		return b
	case b == "":
		return a
	default:
		return a + "\n" + b
	}
}

// disambiguateSourceAnchors ensures YAML anchor names defined in separate
// source pipeline files do not collide once combined into one factory.yaml.
func disambiguateSourceAnchors(sources []sourcePipelineFile) {
	anchorCounts := map[string]int{}
	fileAnchors := make([]map[string]bool, len(sources))
	for i, src := range sources {
		names := map[string]bool{}
		collectAnchorNames(src.doc, names)
		fileAnchors[i] = names
		for anchor := range names {
			anchorCounts[anchor]++
		}
	}

	used := make(map[string]bool, len(anchorCounts))
	for anchor := range anchorCounts {
		used[anchor] = true
	}

	for i, src := range sources {
		needsRename := false
		for anchor := range fileAnchors[i] {
			if anchorCounts[anchor] > 1 {
				needsRename = true
				break
			}
		}
		if !needsRename {
			continue
		}
		renamed := map[*yaml.Node]string{}
		assignRenamedAnchors(src.doc, src.name, anchorCounts, used, renamed)
		applyRenamedAliases(src.doc, renamed)
	}
}

func collectAnchorNames(node *yaml.Node, seen map[string]bool) {
	if node == nil {
		return
	}
	if node.Anchor != "" {
		seen[node.Anchor] = true
	}
	for _, child := range node.Content {
		collectAnchorNames(child, seen)
	}
}

func assignRenamedAnchors(node *yaml.Node, pipeline string, counts map[string]int, used map[string]bool, renamed map[*yaml.Node]string) {
	if node == nil {
		return
	}
	if node.Anchor != "" && counts[node.Anchor] > 1 {
		base := pipeline + "_" + node.Anchor
		candidate := base
		for suffix := 2; used[candidate]; suffix++ {
			candidate = fmt.Sprintf("%s_%d", base, suffix)
		}
		used[candidate] = true
		node.Anchor = candidate
		renamed[node] = candidate
	}
	for _, child := range node.Content {
		assignRenamedAnchors(child, pipeline, counts, used, renamed)
	}
}

func applyRenamedAliases(node *yaml.Node, renamed map[*yaml.Node]string) {
	if node == nil {
		return
	}
	if node.Kind == yaml.AliasNode && node.Alias != nil {
		if next, ok := renamed[node.Alias]; ok {
			node.Value = next
		}
	}
	for _, child := range node.Content {
		applyRenamedAliases(child, renamed)
	}
}

func verifyConsolidatedEquivalence(directory string, original *Factory, proposedYAML []byte) (*Factory, error) {
	if len(proposedYAML) > maxFileBytes {
		return nil, fmt.Errorf("generated %s is %d bytes, exceeding the %d-byte limit; keep the directory layout or shorten pipeline definitions before migrating", FactoryFileName, len(proposedYAML), maxFileBytes)
	}
	scorers, err := loadScorers(directory)
	if err != nil {
		return nil, fmt.Errorf("verify generated %s: scorer: %w", FactoryFileName, err)
	}
	parsed, err := decodeFactoryFile(string(proposedYAML))
	if err != nil {
		return nil, fmt.Errorf("verify generated %s: %w", FactoryFileName, err)
	}
	rawPresets, err := buildConsolidatedPresets(parsed.decoded.Pipelines, original.Agents, scorers)
	if err != nil {
		return nil, fmt.Errorf("verify generated %s: %w", FactoryFileName, err)
	}
	presets, err := resolvePresets(rawPresets)
	if err != nil {
		return nil, fmt.Errorf("verify generated %s: %w", FactoryFileName, err)
	}
	sources := make(map[string]string, len(presets))
	for name := range presets {
		sources[name] = FactoryFileName
	}
	migrated := &Factory{
		Layout:          LayoutConsolidated,
		SchemaVersion:   parsed.meta.schemaVersion,
		Name:            parsed.meta.name,
		Description:     parsed.meta.description,
		AgentDefaults:   parsed.meta.agentDefaults,
		PipelineSources: sources,
		Presets:         presets,
		Automations:     original.Automations,
		Agents:          original.Agents,
		Scorers:         scorers,
		Files:           original.Files,
	}
	if err := compareFactoriesEquivalent(original, migrated); err != nil {
		return nil, err
	}
	if err := migrated.ValidateAutomations(); err != nil {
		return nil, fmt.Errorf("verify migrated automations: %w", err)
	}
	return migrated, nil
}

func compareFactoriesEquivalent(original, migrated *Factory) error {
	if len(original.Presets) != len(migrated.Presets) {
		return fmt.Errorf("equivalence check failed: pipeline count changed from %d to %d", len(original.Presets), len(migrated.Presets))
	}
	for _, name := range slices.Sorted(maps.Keys(original.Presets)) {
		origPreset, ok1 := original.Pipeline(name)
		migPreset, ok2 := migrated.Pipeline(name)
		if !ok1 || !ok2 {
			return fmt.Errorf("equivalence check failed: pipeline %q missing after migration", name)
		}
		if !reflect.DeepEqual(origPreset, migPreset) {
			return fmt.Errorf("equivalence check failed: pipeline %q resolved differently after migration", name)
		}
		if !slices.Equal(original.Needs(origPreset), migrated.Needs(migPreset)) {
			return fmt.Errorf("equivalence check failed: pipeline %q harness routing changed after migration", name)
		}
		for i := range origPreset.Steps {
			origEff := origPreset.EffectiveStep(origPreset.Steps[i])
			migEff := migPreset.EffectiveStep(migPreset.Steps[i])
			if !reflect.DeepEqual(origEff, migEff) {
				return fmt.Errorf("equivalence check failed: pipeline %q step %q changed after migration", name, origEff.Name)
			}
			if !reflect.DeepEqual(original.StepAgents(origEff), migrated.StepAgents(migEff)) {
				return fmt.Errorf("equivalence check failed: pipeline %q step %q agent resolution changed after migration", name, origEff.Name)
			}
			if !reflect.DeepEqual(original.StepScripts(origEff), migrated.StepScripts(migEff)) {
				return fmt.Errorf("equivalence check failed: pipeline %q step %q script resolution changed after migration", name, origEff.Name)
			}
		}
		for _, ov := range []struct{ harness, model string }{
			{"codex", "gpt-5-codex"},
			{"claude", ""},
		} {
			if !reflect.DeepEqual(origPreset.WithOverride(ov.harness, ov.model), migPreset.WithOverride(ov.harness, ov.model)) {
				return fmt.Errorf("equivalence check failed: pipeline %q runtime override (%s/%s) changed after migration", name, ov.harness, ov.model)
			}
		}
	}
	if original.AgentDefaults != migrated.AgentDefaults {
		return fmt.Errorf("equivalence check failed: agent_defaults changed from %+v to %+v after migration", original.AgentDefaults, migrated.AgentDefaults)
	}
	if !reflect.DeepEqual(original.Agents, migrated.Agents) {
		return errors.New("equivalence check failed: agents changed after migration")
	}
	if !reflect.DeepEqual(original.Files, migrated.Files) {
		return errors.New("equivalence check failed: factory files changed after migration")
	}
	if !reflect.DeepEqual(original.Automations, migrated.Automations) {
		return errors.New("equivalence check failed: automations changed after migration")
	}
	return nil
}

func planMigratedManifest(
	directory string,
	sources []sourcePipelineFile,
	manifest Manifest,
	manifestExisted bool,
	proposedYAML []byte,
	shipped fs.FS,
) (Manifest, bool, []string, bool, error) {
	if !manifestExisted {
		return Manifest{Files: map[string]string{}}, false, nil, false, nil
	}

	next := Manifest{Files: make(map[string]string, len(manifest.Files)+1)}
	var removedKeys []string
	hadStaleFactoryKey := false
	for _, rel := range slices.Sorted(maps.Keys(manifest.Files)) {
		if strings.HasPrefix(rel, "pipelines/") || strings.HasPrefix(rel, "presets/") {
			removedKeys = append(removedKeys, rel)
			continue
		}
		if rel == FactoryFileName {
			hadStaleFactoryKey = true
			continue
		}
		next.Files[rel] = manifest.Files[rel]
	}

	shippedFactoryBody, hasShippedFactory, err := readShippedFactoryYAML(shipped)
	if err != nil {
		return Manifest{}, false, nil, false, err
	}

	tracked := false
	if hasShippedFactory {
		shippedFactoryHash := HashBytes(shippedFactoryBody)
		hasOnlyDefault := len(sources) == 1 && sources[0].name == "default"
		defaultStatus, err := preMigrationDefaultStatus(directory, manifest, shippedFactoryBody)
		if err != nil {
			return Manifest{}, false, nil, false, err
		}

		switch defaultStatus {
		case FileCurrent, FileCustomized, FileMissing:
			// Factory was already current/customized (or custom-only without a
			// starter default). Record the current shipped factory.yaml hash so
			// untouched single-default stays FileCurrent and customized/multi-
			// pipeline factories stay FileCustomized without spurious warnings,
			// while future shipped factory.yaml updates still surface a diff.
			next.Files[FactoryFileName] = shippedFactoryHash
			tracked = true
		case FileOutdated:
			if hasOnlyDefault {
				// Sole unedited outdated default pipeline: track the synthesized
				// hash so machinist factory upgrade continues to see FileOutdated
				// and updates factory.yaml automatically.
				next.Files[FactoryFileName] = HashBytes(proposedYAML)
				tracked = true
			}
			// If custom pipelines exist alongside an outdated default, leave
			// factory.yaml untracked (FileEdited) so upgrade shows a diff and
			// never overwrites custom pipelines.
		case FileEdited:
			// Preserve FileEdited status so upgrade shows a diff and never
			// overwrites local edits.
		}
	}
	if hadStaleFactoryKey && !tracked {
		removedKeys = append(removedKeys, FactoryFileName)
		sort.Strings(removedKeys)
	}

	changed := !maps.Equal(manifest.Files, next.Files)
	return next, changed, removedKeys, tracked, nil
}

func preMigrationDefaultStatus(directory string, manifest Manifest, shippedFactoryBody []byte) (FileStatus, error) {
	usesDefault, err := directoryUsesDefaultPipeline(directory, manifest)
	if err != nil {
		return "", err
	}
	if !usesDefault {
		return FileMissing, nil
	}
	derivedDefault, ok, err := extractDirectoryDefaultPipeline(shippedFactoryBody)
	if err != nil {
		return "", err
	}
	if !ok {
		return FileMissing, nil
	}
	installedRel, recorded, err := resolveInstalledShippedFile(directory, "pipelines/default.yaml", manifest)
	if err != nil {
		return "", err
	}
	status, _, err := classifyFile(directory, installedRel, derivedDefault, recorded)
	return status, err
}

func readShippedFactoryYAML(shipped fs.FS) ([]byte, bool, error) {
	files, err := readShippedFiles(shipped)
	if err != nil {
		return nil, false, err
	}
	body, ok := files[FactoryFileName]
	return body, ok, nil
}

func shippedFactoryHasOnlyDefault(body []byte) bool {
	var doc yaml.Node
	if err := yaml.Unmarshal(body, &doc); err != nil || doc.Kind != yaml.DocumentNode || len(doc.Content) == 0 {
		return false
	}
	root := resolveYAMLNode(doc.Content[0])
	if root.Kind != yaml.MappingNode {
		return false
	}
	onlyDefault := false
	for i := 0; i < len(root.Content); i += 2 {
		switch root.Content[i].Value {
		case "agent_defaults":
			defaults, err := parseAgentDefaults(resolveYAMLNode(root.Content[i+1]))
			if err != nil || defaults != (harness.AgentDefaults{}) {
				return false
			}
		case "pipelines":
			pipelines := resolveYAMLNode(root.Content[i+1])
			onlyDefault = pipelines.Kind == yaml.MappingNode && len(pipelines.Content) == 2 && pipelines.Content[0].Value == "default"
		}
	}
	return onlyDefault
}

func writeMigrationBackup(
	backupDir string,
	sources []sourcePipelineFile,
	manifestExisted bool,
	manifestBytes []byte,
	restoreCmds []string,
	hooks migrateHooks,
) error {
	parent := filepath.Dir(backupDir)
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return fmt.Errorf("create parent directory for backup %s: %w", backupDir, err)
	}
	stageDir, err := os.MkdirTemp(parent, ".machinist-migrate-backup-*")
	if err != nil {
		return fmt.Errorf("create backup staging directory in %s: %w", parent, err)
	}
	cleanup := func() {
		_ = os.RemoveAll(stageDir)
	}

	for _, src := range sources {
		dest := filepath.Join(stageDir, filepath.FromSlash(src.relPath))
		if err := os.MkdirAll(filepath.Dir(dest), 0o700); err != nil {
			cleanup()
			return fmt.Errorf("create backup directory for %s: %w", src.relPath, err)
		}
		mode := src.mode
		if mode == 0 {
			mode = 0o600
		}
		if err := os.WriteFile(dest, src.body, mode); err != nil {
			cleanup()
			return fmt.Errorf("backup %s: %w", src.relPath, err)
		}
	}

	if manifestExisted {
		if err := os.WriteFile(filepath.Join(stageDir, ManifestName), manifestBytes, 0o600); err != nil {
			cleanup()
			return fmt.Errorf("backup %s: %w", ManifestName, err)
		}
	}

	restoreNote := formatRestoreNote(restoreCmds)
	if err := os.WriteFile(filepath.Join(stageDir, "RESTORE.txt"), []byte(restoreNote), 0o600); err != nil {
		cleanup()
		return fmt.Errorf("write backup restore note: %w", err)
	}

	if hooks.beforeBackupRename != nil {
		if err := hooks.beforeBackupRename(stageDir, backupDir); err != nil {
			cleanup()
			return fmt.Errorf("finalize backup %s: %w", backupDir, err)
		}
	}
	if err := os.Rename(stageDir, backupDir); err != nil {
		cleanup()
		return fmt.Errorf("finalize backup %s: %w", backupDir, err)
	}
	return nil
}

func formatRestoreCommands(factoryDir, backupDir string, hasPipelines, hasPresets, hasManifest bool) []string {
	cmds := []string{
		fmt.Sprintf("rm -f -- %s", shellQuotePath(filepath.Join(factoryDir, FactoryFileName))),
	}
	if hasPipelines {
		cmds = append(cmds, fmt.Sprintf("mkdir -p -- %s && cp -R -- %s %s",
			shellQuotePath(filepath.Join(factoryDir, "pipelines")),
			shellQuotePath(filepath.Join(backupDir, "pipelines")+string(filepath.Separator)+"."),
			shellQuotePath(filepath.Join(factoryDir, "pipelines")+string(filepath.Separator)),
		))
	}
	if hasPresets {
		cmds = append(cmds, fmt.Sprintf("mkdir -p -- %s && cp -R -- %s %s",
			shellQuotePath(filepath.Join(factoryDir, "presets")),
			shellQuotePath(filepath.Join(backupDir, "presets")+string(filepath.Separator)+"."),
			shellQuotePath(filepath.Join(factoryDir, "presets")+string(filepath.Separator)),
		))
	}
	if hasManifest {
		cmds = append(cmds, fmt.Sprintf("cp -- %s %s",
			shellQuotePath(filepath.Join(backupDir, ManifestName)),
			shellQuotePath(filepath.Join(factoryDir, ManifestName)),
		))
	}
	return cmds
}

func formatRestoreNote(restoreCmds []string) string {
	var out strings.Builder
	out.WriteString("Machinist factory migration backup\n\n")
	out.WriteString("This directory preserves the original directory-layout pipeline files\n")
	out.WriteString("(and manifest.yaml, if present) from before migrating to factory.yaml.\n")
	out.WriteString("It sits outside factory discovery and is ignored by Machinist.\n\n")
	out.WriteString("To restore the original directory layout (for recovery or before\n")
	out.WriteString("downgrading to an older Machinist binary that does not read factory.yaml):\n\n")
	for _, cmd := range restoreCmds {
		out.WriteString("  ")
		out.WriteString(cmd)
		out.WriteByte('\n')
	}
	out.WriteString("\nThen run `machinist factory validate` (and `machinist reload` if running).\n")
	out.WriteString("Once you have verified the migration and committed factory.yaml, you can\n")
	out.WriteString("remove this backup directory (keep it out of git).\n")
	return out.String()
}

func shellQuotePath(path string) string {
	if path == "" {
		return "''"
	}
	safe := true
	for _, r := range path {
		if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || strings.ContainsRune("/._-:@", r)) {
			safe = false
			break
		}
	}
	if safe {
		return path
	}
	return "'" + strings.ReplaceAll(path, "'", "'\"'\"'") + "'"
}

func removeDirIfEmpty(path string) {
	entries, err := os.ReadDir(path)
	if err != nil || len(entries) > 0 {
		return
	}
	_ = os.Remove(path)
}

func dirExists(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.IsDir()
}

func fileExists(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode().IsRegular()
}
