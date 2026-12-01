package model

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/runpod/runpodctl/api"
)

func writeHiddenFixture(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	for name, content := range map[string]string{
		"weights.bin":                    "w",
		".gitattributes":                 "*.bin filter=lfs",
		".huggingface/config.json":       "{}",
		".git/config":                    "[core]",
		"sub/.git/HEAD":                  "ref",
		".env":                           "x",
		".env.local":                     "x",
		"sub/.env.production":            "x",
		"envfile.txt":                    "not hidden",
		"sub/.environment-notes.md":      "not an env file",
		"nested/.envrc-like/readme.md":   "dir name merely resembles",
		"nested/.env.d/keep.txt":         "directory named .env.d is not a file",
		"nested/.git-keep-not-git/x.txt": "x",
		"wt/.git":                        "gitdir: /elsewhere/.git/worktrees/wt",
		"up/.ENV":                        "x",
		"sub/.Env.Local":                 "x",
		".envrc":                         "x",
		".git-credentials":               "x",
		"sub/.netrc":                     "x",
		"up/.GIT/config":                 "[core]",
	} {
		writeTestFile(t, filepath.Join(root, filepath.FromSlash(name)), content)
	}
	return root
}

func TestCollectModelFiles_SkipsGitAndEnvByDefault(t *testing.T) {
	root := writeHiddenFixture(t)

	files, skipped, err := collectModelFilesWithOptions(root, false)
	if err != nil {
		t.Fatalf("collect: %v", err)
	}
	got := strings.Join(collectedNames(files), ",")
	for _, banned := range []string{".git/config", "sub/.git/HEAD", ".env", ".env.local", "sub/.env.production", "wt/.git", "up/.ENV", "sub/.Env.Local", ".envrc", ".git-credentials", "sub/.netrc", "up/.GIT/config"} {
		if containsName(files, banned) {
			t.Errorf("expected %q skipped, got %s", banned, got)
		}
	}
	for _, kept := range []string{"weights.bin", ".gitattributes", ".huggingface/config.json", "envfile.txt", "sub/.environment-notes.md", "nested/.envrc-like/readme.md", "nested/.env.d/keep.txt", "nested/.git-keep-not-git/x.txt"} {
		if !containsName(files, kept) {
			t.Errorf("expected %q kept, got %s", kept, got)
		}
	}
	// .git dir, sub/.git dir, .GIT dir, wt/.git gitfile, .env, .env.local, .ENV,
	// sub/.env.production, sub/.Env.Local, .envrc, .git-credentials, sub/.netrc
	if skipped != 12 {
		t.Errorf("expected 12 skipped entries, got %d", skipped)
	}
}

func TestCollectModelFiles_IncludeHiddenKeepsEverything(t *testing.T) {
	root := writeHiddenFixture(t)

	files, skipped, err := collectModelFilesWithOptions(root, true)
	if err != nil {
		t.Fatalf("collect: %v", err)
	}
	if skipped != 0 {
		t.Errorf("expected nothing skipped with includeHidden, got %d", skipped)
	}
	for _, name := range []string{".git/config", "sub/.git/HEAD", ".env", ".env.local", "sub/.env.production", ".gitattributes", "wt/.git", "up/.ENV", "sub/.Env.Local", ".envrc", ".git-credentials", "sub/.netrc", "up/.GIT/config"} {
		if !containsName(files, name) {
			t.Errorf("expected %q included, got %s", name, strings.Join(collectedNames(files), ","))
		}
	}
}

// TestCollectModelFiles_PinsCheckSensitivityToIncludeHidden pins the scan-time
// flag the upload recheck is gated on. With sensitive entries excluded it must be
// true, so the upload re-runs the confined traversal check; with --include-hidden
// it must be false, so a hidden file the user asked for is not then refused at
// upload time. Hard-coding either value fails one of the two cases.
func TestCollectModelFiles_PinsCheckSensitivityToIncludeHidden(t *testing.T) {
	root := writeHiddenFixture(t)
	for _, include := range []bool{false, true} {
		files, _, err := collectModelFilesWithOptions(root, include)
		if err != nil {
			t.Fatalf("collect(include=%v): %v", include, err)
		}
		if len(files) == 0 {
			t.Fatalf("collect(include=%v): no files collected", include)
		}
		for i := range files {
			info, ok := files[i].info.(*scannedModelInfo)
			if !ok {
				t.Fatalf("include=%v %q: scan info is %T", include, files[i].RelativePath, files[i].info)
			}
			if got, want := info.checkSensitivity, !include; got != want {
				t.Errorf("include=%v %q: checkSensitivity=%v, want %v", include, files[i].RelativePath, got, want)
			}
		}
	}
}

// TestCollectModelFiles_SkippedSymlinkIsNeverResolved pins that a skipped entry
// is decided by name before symlink resolution: a .env link pointing outside the
// model directory is skipped, not rejected as an escape.
func TestCollectModelFiles_SkippedSymlinkIsNeverResolved(t *testing.T) {
	root := t.TempDir()
	writeTestFile(t, filepath.Join(root, "weights.bin"), "w")
	outside := filepath.Join(t.TempDir(), "secret")
	writeTestFile(t, outside, "secret")
	symlinkOrSkip(t, outside, filepath.Join(root, ".env"))

	files, skipped, err := collectModelFilesWithOptions(root, false)
	if err != nil {
		t.Fatalf("collect: %v", err)
	}
	if skipped != 1 || strings.Join(collectedNames(files), ",") != "weights.bin" {
		t.Fatalf("unexpected result: skipped=%d files=%v", skipped, collectedNames(files))
	}
	if _, _, err := collectModelFilesWithOptions(root, true); err == nil {
		t.Fatalf("with --include-hidden the escaping link must still be refused")
	}
}

// TestCollectModelFiles_SensitiveSymlinkTargetIsSkipped pins that the sensitive
// check follows an in-root link to its target: a benign alias name must not
// carry an excluded file (or anything under .git) into the upload.
func TestCollectModelFiles_SensitiveSymlinkTargetIsSkipped(t *testing.T) {
	root := t.TempDir()
	writeTestFile(t, filepath.Join(root, "weights.bin"), "w")
	writeTestFile(t, filepath.Join(root, ".env"), "SECRET")
	writeTestFile(t, filepath.Join(root, ".git", "config"), "[core]")
	writeTestFile(t, filepath.Join(root, "sub", ".git", "HEAD"), "ref")
	writeTestFile(t, filepath.Join(root, "up", ".ENV.Local"), "SECRET")
	writeTestFile(t, filepath.Join(root, "sub", "plain.txt"), "plain")
	symlinkOrSkip(t, ".env", filepath.Join(root, "alias.bin"))
	symlinkOrSkip(t, filepath.Join(".git", "config"), filepath.Join(root, "gitalias.bin"))
	symlinkOrSkip(t, filepath.Join("..", "sub", ".git", "HEAD"), filepath.Join(root, "nested", "headalias.bin"))
	symlinkOrSkip(t, filepath.Join("..", "up", ".ENV.Local"), filepath.Join(root, "nested", "envlocal.bin"))
	symlinkOrSkip(t, ".git", filepath.Join(root, "gitdir-alias"))
	symlinkOrSkip(t, filepath.Join("..", "sub", "plain.txt"), filepath.Join(root, "nested", "ok.txt"))
	// a chain of links ends at the same secret
	symlinkOrSkip(t, "alias.bin", filepath.Join(root, "chain.bin"))

	files, skipped, err := collectModelFilesWithOptions(root, false)
	if err != nil {
		t.Fatalf("collect: %v", err)
	}
	got := strings.Join(collectedNames(files), ",")
	for i := range files {
		f := &files[i]
		if strings.Contains(f.ResolvedPath, ".env") || strings.Contains(strings.ToLower(f.ResolvedPath), ".git") {
			t.Errorf("%s resolves to an excluded file: %s", f.RelativePath, f.ResolvedPath)
		}
	}
	// real entries are skipped by name (.env, .git dir, sub/.git dir, up/.ENV.Local)
	// plus the six aliases above
	if want := "nested/ok.txt,sub/plain.txt,weights.bin"; got != want {
		t.Fatalf("got %s, want %s", got, want)
	}
	if skipped != 4+6 {
		t.Errorf("expected 10 skipped entries, got %d", skipped)
	}
}

func TestCollectModelFiles_SensitiveSymlinkTargetIncludedWithIncludeHidden(t *testing.T) {
	root := t.TempDir()
	writeTestFile(t, filepath.Join(root, ".env"), "SECRET")
	writeTestFile(t, filepath.Join(root, "sub", ".git", "HEAD"), "ref")
	symlinkOrSkip(t, ".env", filepath.Join(root, "alias.bin"))
	symlinkOrSkip(t, filepath.Join("sub", ".git", "HEAD"), filepath.Join(root, "head.bin"))

	files, skipped, err := collectModelFilesWithOptions(root, true)
	if err != nil || skipped != 0 {
		t.Fatalf("collect: skipped=%d err=%v", skipped, err)
	}
	if !containsName(files, "alias.bin") || !containsName(files, "head.bin") {
		t.Fatalf("aliases should be uploaded with --include-hidden, got %v", collectedNames(files))
	}
}

// TestUpload_IncludeHiddenUploadsSensitiveNamedEntries pins the upload path with
// --include-hidden: the scan records that sensitive entries were not excluded
// (checkSensitivity false), so an entry the user explicitly asked for -- a real
// .env or .git/config, or a link resolving onto one -- must reach the upload
// with no sensitivity refusal. Gating the upload-time traversal recheck on the
// containment root alone (root != nil || checkSensitivity) instead of
// checkSensitivity would refuse all three while the rest of the suite stays
// green.
func TestUpload_IncludeHiddenUploadsSensitiveNamedEntries(t *testing.T) {
	root := t.TempDir()
	writeTestFile(t, filepath.Join(root, "weights.bin"), "w")
	writeTestFile(t, filepath.Join(root, ".env"), "SECRET")
	writeTestFile(t, filepath.Join(root, ".git", "config"), "[core]")
	symlinkOrSkip(t, filepath.Join(".git", "config"), filepath.Join(root, "alias"))

	files, skipped, err := collectModelFilesWithOptions(root, true)
	if err != nil || skipped != 0 {
		t.Fatalf("collect: skipped=%d err=%v", skipped, err)
	}
	byName := make(map[string]*modelFile, len(files))
	for i := range files {
		byName[files[i].RelativePath] = &files[i]
	}
	for _, name := range []string{".env", ".git/config", "alias"} {
		file := byName[name]
		if file == nil {
			t.Fatalf("--include-hidden must collect %q, got %v", name, collectedNames(files))
		}
		server, hits := newUnreachableUploadServer(t)
		if err := completeModelUploadFile(t.Context(), uploadFor(server.URL), file.uploadPath(), file.info, nil); err != nil {
			t.Errorf("--include-hidden must upload %q, got %v", name, err)
		}
		if hits() == 0 {
			t.Errorf("%q was accepted but nothing was sent", name)
		}
	}
}

// TestCollectModelFiles_SkipsAliasWhoseAncestorSwappedToSensitiveDuringScan
// pins the scan-time ancestor swap: an alias whose intermediate directory is
// replaced by a link to .git between the lexical resolution and the rooted
// stat must not upload .git/config under the alias. The sensitive check looks
// at the components the confined resolution through the root actually
// traverses, not the stale lexical target.
func TestCollectModelFiles_SkipsAliasWhoseAncestorSwappedToSensitiveDuringScan(t *testing.T) {
	root := t.TempDir()
	writeTestFile(t, filepath.Join(root, ".git", "config"), "[core]")
	writeTestFile(t, filepath.Join(root, "safe", "config"), "ok")
	symlinkOrSkip(t, filepath.Join("safe", "config"), filepath.Join(root, "alias"))
	resolvedRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	safe := filepath.Join(resolvedRoot, "safe")

	orig := afterScanEntryHook
	t.Cleanup(func() { afterScanEntryHook = orig })
	swapped := false
	afterScanEntryHook = func(path string) {
		if swapped || path != filepath.Join(resolvedRoot, "alias") {
			return
		}
		swapped = true
		if err := os.Rename(safe, safe+".aside"); err != nil {
			t.Fatal(err)
		}
		symlinkOrSkip(t, ".git", safe)
	}

	files, _, collectErr := collectModelFilesWithOptions(root, false)
	if !swapped {
		t.Fatal("hook did not run")
	}
	if collectErr != nil {
		t.Fatalf("collect: %v", collectErr)
	}
	for i := range files {
		f := &files[i]
		if strings.Contains(strings.ToLower(f.ResolvedPath), ".git") {
			t.Errorf("%s reached a sensitive file through the swapped ancestor: %s", f.RelativePath, f.ResolvedPath)
		}
	}
	if containsName(files, "alias") {
		t.Fatalf("the alias must be skipped once its target traverses .git, got %v", collectedNames(files))
	}
}

// the same layout without the swap uploads the alias: the check must not
// over-reach when no ancestor leads anywhere sensitive.
func TestCollectModelFiles_AliasThroughBenignDirectoryKept(t *testing.T) {
	root := t.TempDir()
	writeTestFile(t, filepath.Join(root, ".git", "config"), "[core]")
	writeTestFile(t, filepath.Join(root, "safe", "config"), "ok")
	symlinkOrSkip(t, filepath.Join("safe", "config"), filepath.Join(root, "alias"))

	files, _, err := collectModelFilesWithOptions(root, false)
	if err != nil {
		t.Fatalf("collect: %v", err)
	}
	if !containsName(files, "alias") {
		t.Fatalf("the benign alias should be collected, got %v", collectedNames(files))
	}
}

// a link chain whose tail precleans lexically (x -> .git/sub, safe ->
// x/../secret) must resolve like the kernel does: the ".." pops the real
// directory x resolved to, landing on .git/secret, not on "secret".
func TestCollectModelFiles_NestedLinkDotDotNotPrecleaned(t *testing.T) {
	root := t.TempDir()
	writeTestFile(t, filepath.Join(root, ".git", "secret"), "secret")
	writeTestFile(t, filepath.Join(root, ".git", "sub", ".keep"), "")
	symlinkOrSkip(t, filepath.Join(".git", "sub"), filepath.Join(root, "x"))
	writeTestFile(t, filepath.Join(root, "safe", "secret"), "benign")
	symlinkOrSkip(t, filepath.Join("safe", "secret"), filepath.Join(root, "alias"))
	resolvedRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	safe := filepath.Join(resolvedRoot, "safe")

	orig := afterScanEntryHook
	t.Cleanup(func() { afterScanEntryHook = orig })
	swapped := false
	afterScanEntryHook = func(path string) {
		if swapped || path != filepath.Join(resolvedRoot, "alias") {
			return
		}
		swapped = true
		if err := os.Rename(safe, safe+".aside"); err != nil {
			t.Fatal(err)
		}
		// the target is written literally: filepath.Join would preclean "x/.."
		// to ".", destroying the ".." traversal this test exists to pin.
		symlinkOrSkip(t, "x/..", safe)
	}

	files, _, collectErr := collectModelFilesWithOptions(root, false)
	if !swapped {
		t.Fatal("hook did not run")
	}
	if collectErr != nil {
		t.Fatalf("collect: %v", collectErr)
	}
	if containsName(files, "alias") {
		t.Fatalf("a link chain resolving through x/../ into .git must be skipped, got %v", collectedNames(files))
	}
}

// the three-state sequence deanq named: the scan's stat sees the sensitive
// layout, the scan's sensitivity check sees a benign one, and the upload opens
// the sensitive layout again. The upload-time recheck must refuse, before any
// request is made.
func TestUpload_AncestorSwappedBackToSensitiveRefused(t *testing.T) {
	root := t.TempDir()
	writeTestFile(t, filepath.Join(root, ".git", "config"), "[core]")
	writeTestFile(t, filepath.Join(root, "safe", "config"), "benign")
	symlinkOrSkip(t, filepath.Join("safe", "config"), filepath.Join(root, "alias"))
	resolvedRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	safe := filepath.Join(resolvedRoot, "safe")
	makeSensitive := func(t *testing.T) {
		t.Helper()
		if renameErr := os.Rename(safe, safe+".aside"); renameErr != nil {
			t.Fatal(renameErr)
		}
		symlinkOrSkip(t, ".git", safe)
	}
	makeBenign := func(t *testing.T) {
		t.Helper()
		if removeErr := os.Remove(safe); removeErr != nil {
			t.Fatal(removeErr)
		}
		if renameErr := os.Rename(safe+".aside", safe); renameErr != nil {
			t.Fatal(renameErr)
		}
	}

	origScan, origTraversal := afterScanEntryHook, beforeTraversalCheckHook
	t.Cleanup(func() { afterScanEntryHook, beforeTraversalCheckHook = origScan, origTraversal })
	phase := 0
	afterScanEntryHook = func(path string) {
		if phase != 0 || path != filepath.Join(resolvedRoot, "alias") {
			return
		}
		phase = 1
		makeSensitive(t) // state 1: the rooted stat records .git/config
	}
	beforeTraversalCheckHook = func(path string) {
		if phase != 1 || path != filepath.Join(resolvedRoot, "alias") {
			return
		}
		phase = 2
		makeBenign(t) // state 2: the sensitivity check sees the benign layout
	}

	files, _, err := collectModelFilesWithOptions(root, false)
	if err != nil {
		t.Fatalf("collect: %v", err)
	}
	if phase != 2 || !containsName(files, "alias") {
		t.Fatalf("premise: the alias must pass the benign phase (phase=%d files=%v)", phase, collectedNames(files))
	}
	var file *modelFile
	for i := range files {
		if files[i].RelativePath == "alias" {
			file = &files[i]
		}
	}
	if file == nil {
		t.Fatal("alias missing from the collected files")
	}

	server, hits := newUnreachableUploadServer(t)
	origBetween := betweenLstatAndOpenHook
	t.Cleanup(func() { betweenLstatAndOpenHook = origBetween })
	betweenLstatAndOpenHook = func(string) { makeSensitive(t) } // state 3: sensitive again at the upload

	err = completeModelUploadFile(t.Context(), uploadFor(server.URL), file.uploadPath(), file.info, nil)
	if err == nil {
		t.Fatal("expected the upload-time recheck to refuse the swapped-back ancestor")
	}
	if !strings.Contains(err.Error(), "sensitive") {
		t.Fatalf("expected a sensitivity refusal, got %v", err)
	}
	if hits() != 0 {
		t.Fatalf("nothing may be sent, server saw %d request(s)", hits())
	}
}

// TestUpload_AncestorSwappedInCheckToOpenWindowRefused closes the last gap of
// the sequence above: the scan pins .git/config's identity (state 1), its
// sensitivity check and the upload-time recheck both see the benign layout,
// and the ancestor is swapped back to the .git link only after the recheck,
// immediately before the open. A link-following open would land on the pinned
// .git/config and pass the identity check; the component-wise open must not.
func TestUpload_AncestorSwappedInCheckToOpenWindowRefused(t *testing.T) {
	root := t.TempDir()
	writeTestFile(t, filepath.Join(root, ".git", "config"), "[core]")
	writeTestFile(t, filepath.Join(root, "safe", "config"), "benign")
	symlinkOrSkip(t, filepath.Join("safe", "config"), filepath.Join(root, "alias"))
	resolvedRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	safe := filepath.Join(resolvedRoot, "safe")
	makeSensitive := func(t *testing.T) {
		t.Helper()
		if renameErr := os.Rename(safe, safe+".aside"); renameErr != nil {
			t.Fatal(renameErr)
		}
		symlinkOrSkip(t, ".git", safe)
	}
	makeBenign := func(t *testing.T) {
		t.Helper()
		if removeErr := os.Remove(safe); removeErr != nil {
			t.Fatal(removeErr)
		}
		if renameErr := os.Rename(safe+".aside", safe); renameErr != nil {
			t.Fatal(renameErr)
		}
	}

	origScan, origTraversal, origOpen := afterScanEntryHook, beforeTraversalCheckHook, beforeScannedOpenHook
	t.Cleanup(func() {
		afterScanEntryHook, beforeTraversalCheckHook, beforeScannedOpenHook = origScan, origTraversal, origOpen
	})
	phase := 0
	afterScanEntryHook = func(path string) {
		if phase != 0 || path != filepath.Join(resolvedRoot, "alias") {
			return
		}
		phase = 1
		makeSensitive(t) // the rooted stat records .git/config
	}
	beforeTraversalCheckHook = func(path string) {
		if phase != 1 || path != filepath.Join(resolvedRoot, "alias") {
			return
		}
		phase = 2
		makeBenign(t) // the scan's sensitivity check sees the benign layout
	}

	files, _, err := collectModelFilesWithOptions(root, false)
	if err != nil {
		t.Fatalf("collect: %v", err)
	}
	var file *modelFile
	for i := range files {
		if files[i].RelativePath == "alias" {
			file = &files[i]
		}
	}
	if phase != 2 || file == nil {
		t.Fatalf("premise: the alias must pass the benign phase (phase=%d files=%v)", phase, collectedNames(files))
	}
	gitConfig, err := os.Stat(filepath.Join(resolvedRoot, ".git", "config"))
	if err != nil {
		t.Fatal(err)
	}
	if scanned, ok := file.info.(*scannedModelInfo); !ok || !os.SameFile(scanned.FileInfo, gitConfig) {
		t.Fatal("premise: the scan must have pinned .git/config's identity")
	}

	server, hits := newUnreachableUploadServer(t)
	swapped := false
	beforeScannedOpenHook = func(string) { // the upload-time recheck saw the benign layout; swap now
		swapped = true
		makeSensitive(t)
	}

	err = completeModelUploadFile(t.Context(), uploadFor(server.URL), file.uploadPath(), file.info, nil)
	if !swapped {
		t.Fatal("premise: the check-to-open hook did not run")
	}
	if err == nil {
		t.Fatal("expected the open to refuse an ancestor swapped after the recheck")
	}
	if !strings.Contains(err.Error(), "changed since it was checked") {
		t.Fatalf("expected a path-changed refusal, got %v", err)
	}
	if hits() != 0 {
		t.Fatalf("nothing may be sent, server saw %d request(s)", hits())
	}
}

func containsName(files []modelFile, name string) bool {
	for i := range files {
		if files[i].RelativePath == name {
			return true
		}
	}
	return false
}

func TestIncludeHiddenFlagRegistered(t *testing.T) {
	if AddModelToRepoCmd.Flags().Lookup("include-hidden") == nil || addCmd.Flags().Lookup("include-hidden") == nil {
		t.Fatalf("--include-hidden must be registered on both add commands")
	}
}

// TestRunAddModel_HiddenFilesSkippedUnlessIncluded runs the real add flow and
// checks which names reach the upload batch and that the notice carries a count
// but no names.
func TestRunAddModel_HiddenFilesSkippedUnlessIncluded(t *testing.T) {
	for _, include := range []bool{false, true} {
		resetAddModelGlobals(t)
		stubAddModelUploadSeams(t)

		var sent []string
		inner := createModelRepoUploadBatch
		createModelRepoUploadBatch = func(input *api.CreateModelRepoUploadBatchInput) (*api.ModelRepoUploadBatchResult, error) {
			for _, f := range input.Files {
				sent = append(sent, f.FileName)
			}
			return inner(input)
		}

		dir := t.TempDir()
		writeTestFile(t, filepath.Join(dir, "weights.bin"), "w")
		writeTestFile(t, filepath.Join(dir, ".gitattributes"), "x")
		writeTestFile(t, filepath.Join(dir, ".git", "config"), "[core]")
		writeTestFile(t, filepath.Join(dir, ".env.local"), "CONTENTMARKER")

		addModelOwner = "user-id"
		addModelName = "test-model"
		addModelDirectoryPath = dir
		addModelIncludeHidden = include

		_, stderr := captureStdStreams(t, func() {
			if err := runAddModel(newTestAddModelCommand(), nil); err != nil {
				t.Fatalf("runAddModel(include=%v): %v", include, err)
			}
		})

		joined := strings.Join(sent, ",")
		if include {
			if !strings.Contains(joined, ".git/config") || !strings.Contains(joined, ".env.local") {
				t.Errorf("include-hidden: expected hidden files uploaded, sent %s", joined)
			}
			if strings.Contains(stderr, "skipped") {
				t.Errorf("include-hidden: unexpected skip notice %q", stderr)
			}
			continue
		}
		if strings.Contains(joined, ".git/config") || strings.Contains(joined, ".env.local") {
			t.Errorf("default: sensitive files were uploaded: %s", joined)
		}
		if !strings.Contains(joined, ".gitattributes") || !strings.Contains(joined, "weights.bin") {
			t.Errorf("default: expected weights.bin and .gitattributes uploaded, sent %s", joined)
		}
		if !strings.Contains(stderr, "skipped 2 sensitive entries") || strings.Contains(stderr, "CONTENTMARKER") || strings.Contains(stderr, ".env.local") {
			t.Errorf("default: unexpected notice %q", stderr)
		}
	}
}
