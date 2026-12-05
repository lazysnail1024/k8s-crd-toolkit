package main

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"flag"
	"fmt"
	"hash/crc32"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

type snapshotManifest struct {
	Module         string            `json:"module"`
	Version        string            `json:"version"`
	Origin         string            `json:"origin"`
	Published      bool              `json:"published"`
	SourceSHA256   string            `json:"sourceSHA256"`
	ContractSHA256 string            `json:"contractSHA256"`
	ZipSHA256      string            `json:"zipSHA256"`
	Files          map[string]string `json:"files"`
}

var runtimeDirs = []string{"source", "edit", "yamlview", "yamlvalue", "schemaquery", "index", "workspace"}
var runtimeRootFiles = []string{"go.mod", "go.sum", "LICENSE", "CONTRACT.md"}

func collectRuntimeFiles(root string) ([]string, map[string][]byte, error) {
	paths := make([]string, 0, 128)
	for _, f := range runtimeRootFiles {
		paths = append(paths, filepath.Join(root, f))
	}
	for _, dir := range runtimeDirs {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, d os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				return nil
			}
			if strings.HasSuffix(d.Name(), "_test.go") {
				return nil
			}
			paths = append(paths, path)
			return nil
		})
		if err != nil {
			return nil, nil, err
		}
	}
	relMap := map[string][]byte{}
	relNames := make([]string, 0, len(paths))
	for _, p := range paths {
		info, err := os.Lstat(p)
		if err != nil {
			return nil, nil, fmt.Errorf("missing runtime input %s: %w", p, err)
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return nil, nil, fmt.Errorf("missing/linked runtime input: %s", p)
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return nil, nil, err
		}
		relPosix := filepath.ToSlash(rel)
		b, err := os.ReadFile(p)
		if err != nil {
			return nil, nil, err
		}
		relMap[relPosix] = b
		relNames = append(relNames, relPosix)
	}
	sort.Strings(relNames)
	return relNames, relMap, nil
}

// buildDeterministicStoredZip reproduces Python zipfile.ZipFile(ZIP_STORED)
// with create_system=3, external_attr=0100644<<16, and date_time=(1980,1,1,0,0,0)
// byte-for-byte so downstream snapshot lock hashes remain identical.
func buildDeterministicStoredZip(prefix string, names []string, contents map[string][]byte) []byte {
	const (
		versionMadeBy  uint16 = (3 << 8) | 20 // Unix, ZIP 2.0
		versionNeeded  uint16 = 20
		dosTime        uint16 = 0x0000 // 00:00:00
		dosDate        uint16 = 0x0021 // 1980-01-01
		unixRegular644 uint32 = 0o100644 << 16
	)
	var body bytes.Buffer
	var cdir bytes.Buffer
	for _, rel := range names {
		data := contents[rel]
		entryName := []byte(prefix + rel)
		crc := crc32.ChecksumIEEE(data)
		size := uint32(len(data))
		offset := uint32(body.Len())

		// Local file header (30 bytes + filename)
		var lh [30]byte
		binary.LittleEndian.PutUint32(lh[0:4], 0x04034b50)
		binary.LittleEndian.PutUint16(lh[4:6], versionNeeded)
		binary.LittleEndian.PutUint16(lh[6:8], 0)
		binary.LittleEndian.PutUint16(lh[8:10], 0) // STORE
		binary.LittleEndian.PutUint16(lh[10:12], dosTime)
		binary.LittleEndian.PutUint16(lh[12:14], dosDate)
		binary.LittleEndian.PutUint32(lh[14:18], crc)
		binary.LittleEndian.PutUint32(lh[18:22], size)
		binary.LittleEndian.PutUint32(lh[22:26], size)
		binary.LittleEndian.PutUint16(lh[26:28], uint16(len(entryName)))
		binary.LittleEndian.PutUint16(lh[28:30], 0)
		body.Write(lh[:])
		body.Write(entryName)
		body.Write(data)

		// Central directory file header (46 bytes + filename)
		var ch [46]byte
		binary.LittleEndian.PutUint32(ch[0:4], 0x02014b50)
		binary.LittleEndian.PutUint16(ch[4:6], versionMadeBy)
		binary.LittleEndian.PutUint16(ch[6:8], versionNeeded)
		binary.LittleEndian.PutUint16(ch[8:10], 0)
		binary.LittleEndian.PutUint16(ch[10:12], 0) // STORE
		binary.LittleEndian.PutUint16(ch[12:14], dosTime)
		binary.LittleEndian.PutUint16(ch[14:16], dosDate)
		binary.LittleEndian.PutUint32(ch[16:20], crc)
		binary.LittleEndian.PutUint32(ch[20:24], size)
		binary.LittleEndian.PutUint32(ch[24:28], size)
		binary.LittleEndian.PutUint16(ch[28:30], uint16(len(entryName)))
		binary.LittleEndian.PutUint16(ch[30:32], 0)
		binary.LittleEndian.PutUint16(ch[32:34], 0)
		binary.LittleEndian.PutUint16(ch[34:36], 0)
		binary.LittleEndian.PutUint16(ch[36:38], 0)
		binary.LittleEndian.PutUint32(ch[38:42], unixRegular644)
		binary.LittleEndian.PutUint32(ch[42:46], offset)
		cdir.Write(ch[:])
		cdir.Write(entryName)
	}
	cdirOffset := uint32(body.Len())
	cdirSize := uint32(cdir.Len())
	body.Write(cdir.Bytes())

	// End of central directory record (22 bytes)
	var eocd [22]byte
	binary.LittleEndian.PutUint32(eocd[0:4], 0x06054b50)
	binary.LittleEndian.PutUint16(eocd[4:6], 0)
	binary.LittleEndian.PutUint16(eocd[6:8], 0)
	binary.LittleEndian.PutUint16(eocd[8:10], uint16(len(names)))
	binary.LittleEndian.PutUint16(eocd[10:12], uint16(len(names)))
	binary.LittleEndian.PutUint32(eocd[12:16], cdirSize)
	binary.LittleEndian.PutUint32(eocd[16:20], cdirOffset)
	binary.LittleEndian.PutUint16(eocd[20:22], 0)
	body.Write(eocd[:])
	return body.Bytes()
}

func createSnapshot(root, destination string) (snapshotManifest, error) {
	absDest, err := filepath.Abs(destination)
	if err != nil {
		return snapshotManifest{}, err
	}
	if err := os.MkdirAll(absDest, 0o755); err != nil {
		return snapshotManifest{}, err
	}
	names, contents, err := collectRuntimeFiles(root)
	if err != nil {
		return snapshotManifest{}, err
	}
	hashes := make(map[string]string, len(names))
	for _, n := range names {
		hashes[n] = sha256Bytes(contents[n])
	}
	var compact bytes.Buffer
	enc := json.NewEncoder(&compact)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(hashes); err != nil {
		return snapshotManifest{}, err
	}
	digest := sha256Bytes(bytes.TrimRight(compact.Bytes(), "\n"))
	version := "v0.0.0-local.g" + digest[:16]

	zipBytes := buildDeterministicStoredZip(modulePath+"@"+version+"/", names, contents)
	base := filepath.Join(absDest, filepath.FromSlash(modulePath), "@v")
	if err := os.MkdirAll(base, 0o755); err != nil {
		return snapshotManifest{}, err
	}
	infoBytes := []byte(fmt.Sprintf("{\"Version\": \"%s\"}\n", version))
	artifacts := map[string][]byte{
		".zip":  zipBytes,
		".mod":  contents["go.mod"],
		".info": infoBytes,
	}
	for suffix, data := range artifacts {
		p := filepath.Join(base, version+suffix)
		if existing, err := os.ReadFile(p); err == nil {
			if !bytes.Equal(existing, data) {
				return snapshotManifest{}, fmt.Errorf("immutable version content mismatch: %s", p)
			}
		}
		if err := os.WriteFile(p, data, 0o644); err != nil {
			return snapshotManifest{}, err
		}
	}
	entries, err := os.ReadDir(base)
	if err != nil {
		return snapshotManifest{}, err
	}
	var versions []string
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".info") {
			versions = append(versions, strings.TrimSuffix(e.Name(), ".info"))
		}
	}
	sort.Strings(versions)
	if err := os.WriteFile(filepath.Join(base, "list"), []byte(strings.Join(versions, "\n")+"\n"), 0o644); err != nil {
		return snapshotManifest{}, err
	}
	m := snapshotManifest{
		Module:         modulePath,
		Version:        version,
		Origin:         "local-content-snapshot",
		Published:      false,
		SourceSHA256:   digest,
		ContractSHA256: hashes["CONTRACT.md"],
		ZipSHA256:      sha256Bytes(zipBytes),
		Files:          hashes,
	}
	if err := writeJSONFile(filepath.Join(absDest, "manifest.json"), m); err != nil {
		return snapshotManifest{}, err
	}
	return m, nil
}

func verifySnapshotMatchesCommit(root, commit string, m snapshotManifest) (map[string]any, error) {
	if _, err := os.Stat(filepath.Join(root, ".git")); err != nil {
		return nil, fmt.Errorf("source commit verification requires Git metadata")
	}
	rev := runCmd(root, nil, 30*time.Second, "git", "rev-parse", "--verify", commit+"^{commit}")
	if rev.ExitCode != 0 {
		return nil, fmt.Errorf("invalid source commit %q: %s", commit, rev.Stderr)
	}
	resolved := strings.TrimSpace(rev.Stdout)

	lsArgs := append([]string{"git", "ls-tree", "-r", "-z", "--full-tree", resolved, "--"}, runtimeRootFiles...)
	lsArgs = append(lsArgs, runtimeDirs...)
	ls := runCmd(root, nil, 30*time.Second, lsArgs...)
	if ls.ExitCode != 0 {
		return nil, fmt.Errorf("git ls-tree failed: %s", ls.Stderr)
	}
	committed := map[string]string{}
	for _, entry := range strings.Split(ls.Stdout, "\x00") {
		if entry == "" {
			continue
		}
		meta, name, ok := strings.Cut(entry, "\t")
		if !ok {
			return nil, fmt.Errorf("malformed ls-tree entry %q", entry)
		}
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		parts := strings.Fields(meta)
		if len(parts) != 3 || parts[1] != "blob" {
			return nil, fmt.Errorf("invalid committed runtime entry: %s", name)
		}
		if _, dup := committed[name]; dup {
			return nil, fmt.Errorf("duplicate committed runtime entry: %s", name)
		}
		committed[name] = parts[2]
	}
	names := make([]string, 0, len(m.Files))
	for n := range m.Files {
		names = append(names, n)
	}
	sort.Strings(names)
	if len(names) == 0 {
		return nil, fmt.Errorf("empty runtime snapshot")
	}
	hashArgs := []string{"git", "hash-object", "--no-filters", "--"}
	for _, n := range names {
		hashArgs = append(hashArgs, filepath.Join(root, filepath.FromSlash(n)))
	}
	ho := runCmd(root, nil, 30*time.Second, hashArgs...)
	if ho.ExitCode != 0 {
		return nil, fmt.Errorf("git hash-object failed: %s", ho.Stderr)
	}
	objs := strings.Split(strings.TrimRight(ho.Stdout, "\r\n"), "\n")
	if len(objs) != len(names) {
		return nil, fmt.Errorf("incomplete checkout blob hashes: got %d want %d", len(objs), len(names))
	}
	checked := map[string]string{}
	for i, n := range names {
		checked[n] = strings.TrimSpace(objs[i])
	}
	allSet := map[string]bool{}
	for k := range committed {
		allSet[k] = true
	}
	for k := range m.Files {
		allSet[k] = true
	}
	allNames := make([]string, 0, len(allSet))
	for k := range allSet {
		allNames = append(allNames, k)
	}
	sort.Strings(allNames)
	filesProv := map[string]any{}
	allMatch := true
	for _, n := range allNames {
		exp, hasExp := committed[n]
		act, hasAct := checked[n]
		dig, hasDig := m.Files[n]
		diskHash, _ := sha256File(filepath.Join(root, filepath.FromSlash(n)))
		ok := hasExp && hasAct && hasDig && exp == act && diskHash == dig
		if !ok {
			allMatch = false
		}
		filesProv[n] = map[string]any{
			"commitObject":   exp,
			"checkoutObject": act,
			"matchesCommit":  ok,
		}
	}
	prov := map[string]any{
		"available": true,
		"commit":    resolved,
		"fileCount": len(allNames),
		"matched":   allMatch,
		"files":     filesProv,
	}
	if !allMatch {
		return prov, fmt.Errorf("module snapshot differs from committed source bytes at %s", resolved)
	}
	return prov, nil
}

func cmdSnapshot(args []string) error {
	fs := flag.NewFlagSet("snapshot", flag.ContinueOnError)
	rootFlag := fs.String("root", "", "repository root")
	outFlag := fs.String("output", "artifacts/module-proxy", "output directory for local proxy")
	commitFlag := fs.String("source-commit", "", "optional commit SHA to verify snapshot bytes against")
	if err := fs.Parse(args); err != nil {
		return err
	}
	root, err := findRepoRoot(*rootFlag)
	if err != nil {
		return err
	}
	outDir := *outFlag
	if !filepath.IsAbs(outDir) {
		outDir = filepath.Join(root, outDir)
	}
	m, err := createSnapshot(root, outDir)
	if err != nil {
		return err
	}
	if *commitFlag != "" {
		if _, err := verifySnapshotMatchesCommit(root, *commitFlag, m); err != nil {
			return err
		}
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetEscapeHTML(false)
	return enc.Encode(m)
}
