package model

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/runpod/runpodctl/api"
)

// STO-446: runpodctl model add --delete-my-model-files-after-upload deletes
// only the local files that were part of THIS run's upload, and only after
// the model version hash is confirmed server-side. It must never delete
// anything before that confirmation, and must fail loudly (non-zero exit,
// no silent partial success) if confirmation or deletion does not fully
// succeed.

func TestValidateAddModelFlagsRequiresModelPathForDeleteAfterUpload(t *testing.T) {
	resetAddModelGlobals(t)

	addModelDeleteAfterUpload = true
	addModelWaitForHash = true // satisfied, so only the model-path gap should trip

	err := validateAddModelFlags()
	if err == nil || !strings.Contains(err.Error(), "--delete-my-model-files-after-upload requires --model-path") {
		t.Fatalf("expected model-path requirement error, got %v", err)
	}
}

func TestValidateAddModelFlagsRequiresWaitForHashForDeleteAfterUpload(t *testing.T) {
	resetAddModelGlobals(t)

	addModelDeleteAfterUpload = true
	addModelDirectoryPath = "/tmp/some-model-dir" // satisfied, so only the wait-for-hash gap should trip

	err := validateAddModelFlags()
	if err == nil || !strings.Contains(err.Error(), "--delete-my-model-files-after-upload requires --wait-for-hash") {
		t.Fatalf("expected wait-for-hash requirement error, got %v", err)
	}
}

func TestValidateAddModelFlagsAllowsDeleteAfterUploadWithBothRequirements(t *testing.T) {
	resetAddModelGlobals(t)

	addModelDeleteAfterUpload = true
	addModelDirectoryPath = "/tmp/some-model-dir"
	addModelWaitForHash = true

	if err := validateAddModelFlags(); err != nil {
		t.Fatalf("expected no error once both requirements are satisfied, got %v", err)
	}
}

// stubAddModelUploadSeams wires every seam runAddModel needs for a
// model-path + wait-for-hash upload to succeed, returning the confirmed
// hash immediately (no polling). Tests override individual seams after
// calling this to exercise failure paths.
func stubAddModelUploadSeams(t *testing.T) {
	t.Helper()

	oldAddModelToRepo := addModelToRepo
	oldCreateModelRepoUploadBatch := createModelRepoUploadBatch
	oldCompleteModelUploadFile := completeModelUploadFile
	oldCompleteModelRepoUploadAll := completeModelRepoUploadAll
	oldGetModelsForAdd := getModelsForAdd
	t.Cleanup(func() {
		addModelToRepo = oldAddModelToRepo
		createModelRepoUploadBatch = oldCreateModelRepoUploadBatch
		completeModelUploadFile = oldCompleteModelUploadFile
		completeModelRepoUploadAll = oldCompleteModelRepoUploadAll
		getModelsForAdd = oldGetModelsForAdd
	})

	addModelToRepo = func(input *api.AddModelToRepoInput) (*api.Model, error) {
		return &api.Model{ID: "model-id", Owner: "user-id", Name: "test-model", Provider: "huggingface"}, nil
	}
	createModelRepoUploadBatch = func(input *api.CreateModelRepoUploadBatchInput) (*api.ModelRepoUploadBatchResult, error) {
		uploads := make([]*api.ModelRepoUpload, len(input.Files))
		for i, file := range input.Files {
			uploads[i] = &api.ModelRepoUpload{SessionID: "session-" + file.FileName, Key: "key-" + file.FileName}
		}
		return &api.ModelRepoUploadBatchResult{
			Success: true,
			Model:   &api.Model{ID: "model-id", Owner: "user-id", Name: "test-model", Provider: "LOCAL"},
			Version: &api.ModelVersion{UUID: "version-uuid"},
			Uploads: uploads,
		}, nil
	}
	completeModelUploadFile = func(_ context.Context, _ *api.ModelRepoUpload, _ string, _ os.FileInfo, _ modelUploadProgress) error {
		return nil
	}
	completeModelRepoUploadAll = func(sessionIDs []string) ([]*api.CompleteModelRepoUploadResult, error) {
		completions := make([]*api.CompleteModelRepoUploadResult, len(sessionIDs))
		for i, sessionID := range sessionIDs {
			completions[i] = &api.CompleteModelRepoUploadResult{SessionID: sessionID, Status: "completed"}
		}
		return completions, nil
	}
	getModelsForAdd = func(input *api.GetModelsInput) ([]*api.Model, error) {
		return []*api.Model{{
			ID:       "model-id",
			Owner:    "user-id",
			Name:     "test-model",
			Provider: "LOCAL",
			Versions: []*api.ModelVersion{{UUID: "version-uuid", Hash: "hash-123", Status: api.ModelVersionStatusPodReady}},
		}}, nil
	}
}

func TestRunAddModelDeleteAfterUploadRemovesOnlyVerifiedFiles(t *testing.T) {
	resetAddModelGlobals(t)
	stubAddModelUploadSeams(t)

	modelDir := t.TempDir()
	weightsPath := filepath.Join(modelDir, "weights.bin")
	configPath := filepath.Join(modelDir, "config.json")
	if err := os.WriteFile(weightsPath, []byte("weights"), 0600); err != nil {
		t.Fatalf("write weights file: %v", err)
	}
	if err := os.WriteFile(configPath, []byte("config"), 0600); err != nil {
		t.Fatalf("write config file: %v", err)
	}

	addModelOwner = "user-id"
	addModelName = "test-model"
	addModelDirectoryPath = modelDir
	addModelWaitForHash = true
	addModelDeleteAfterUpload = true
	addModelVerbose = true

	cmd := newTestAddModelCommand()
	stdout, stderr := captureStdStreams(t, func() {
		if err := runAddModel(cmd, nil); err != nil {
			t.Fatalf("runAddModel: %v", err)
		}
	})

	if _, err := os.Stat(weightsPath); !os.IsNotExist(err) {
		t.Fatalf("expected weights.bin to be deleted after verified upload, stat err: %v", err)
	}
	if _, err := os.Stat(configPath); !os.IsNotExist(err) {
		t.Fatalf("expected config.json to be deleted after verified upload, stat err: %v", err)
	}

	if !strings.Contains(stderr, "deleted 2 verified model file(s)") {
		t.Fatalf("expected deletion confirmation on stderr, got %q", stderr)
	}

	var output modelAddOutput
	if err := json.Unmarshal([]byte(stdout), &output); err != nil {
		t.Fatalf("decode output: %v\n%s", err, stdout)
	}
	if output.DeletedModelFiles != 2 {
		t.Fatalf("expected 2 deleted files reported, got %d", output.DeletedModelFiles)
	}
	if output.DeletedModelFilesBytes != int64(len("weights")+len("config")) {
		t.Fatalf("expected deleted bytes to match file sizes, got %d", output.DeletedModelFilesBytes)
	}
}

func TestRunAddModelDeleteAfterUploadLeavesFilesWhenHashConfirmationFails(t *testing.T) {
	resetAddModelGlobals(t)
	stubAddModelUploadSeams(t)

	// leave sleepModelHashPoll as the real waitModelHashPoll: with
	// addModelHashTimeout set to 1ns below, the context is already expired by
	// the time the poll loop calls it, so its ctx.Done() case fires
	// immediately and the loop reports a timeout on its next check — the
	// hash lookup below never needs to return a real hash.
	modelDir := t.TempDir()
	weightsPath := filepath.Join(modelDir, "weights.bin")
	if err := os.WriteFile(weightsPath, []byte("weights"), 0600); err != nil {
		t.Fatalf("write weights file: %v", err)
	}

	getModelsForAdd = func(input *api.GetModelsInput) ([]*api.Model, error) {
		// the real hash never shows up: the version keeps the placeholder hash the
		// api assigns at creation, which is exactly the state that must NOT count
		// as confirmation for deleting local files.
		return []*api.Model{{
			ID:       "model-id",
			Owner:    "user-id",
			Name:     "test-model",
			Provider: "LOCAL",
			Versions: []*api.ModelVersion{{UUID: "version-uuid", Hash: "ph-0123456789abcdef", Status: api.ModelVersionStatusNeedsHash}},
		}}, nil
	}

	addModelOwner = "user-id"
	addModelName = "test-model"
	addModelDirectoryPath = modelDir
	addModelWaitForHash = true
	addModelDeleteAfterUpload = true
	addModelHashTimeout = 1 // nanoseconds; context.WithTimeout expires immediately

	cmd := newTestAddModelCommand()
	var runErr error
	captureStdStreams(t, func() {
		runErr = runAddModel(cmd, nil)
	})

	if runErr == nil {
		t.Fatal("expected non-zero error when hash confirmation fails")
	}
	if !strings.Contains(runErr.Error(), "timed out waiting for the model version to become deployable") {
		t.Fatalf("expected timeout error, got %v", runErr)
	}

	if _, err := os.Stat(weightsPath); err != nil {
		t.Fatalf("expected weights.bin to remain on disk when the version never became deployable, stat err: %v", err)
	}
}

func TestDeleteVerifiedModelFilesReturnsNonZeroOnPartialFailure(t *testing.T) {
	oldRemove := removeModelFileInRoot
	t.Cleanup(func() { removeModelFileInRoot = oldRemove })

	modelDir := t.TempDir()
	writeTestFile(t, filepath.Join(modelDir, "a.bin"), "aaaaaaaaaa")
	writeTestFile(t, filepath.Join(modelDir, "b.bin"), "bbbbbbbbbbbbbbbbbbbb")
	writeTestFile(t, filepath.Join(modelDir, "c.bin"), "cccccccccccccccccccccccccccccc")

	files, err := collectModelFiles(modelDir)
	if err != nil || len(files) != 3 {
		t.Fatalf("collect: %v %+v", err, files)
	}

	oldDir := addModelDirectoryPath
	addModelDirectoryPath = modelDir
	t.Cleanup(func() { addModelDirectoryPath = oldDir })

	var removed []string
	removeModelFileInRoot = func(_ *os.Root, name string) error {
		if strings.HasSuffix(name, "b.bin") {
			return errors.New("permission denied")
		}
		removed = append(removed, name)
		return nil
	}

	deletedCount, deletedBytes, _, err := deleteVerifiedModelFiles(files)

	if err == nil {
		t.Fatal("expected error when one of the files fails to delete")
	}
	if !strings.Contains(err.Error(), "failed to delete 1 of 3 model file(s)") {
		t.Fatalf("expected partial-failure summary in error, got %v", err)
	}
	if !strings.Contains(err.Error(), "b.bin: permission denied") {
		t.Fatalf("expected the specific failing file in the error, got %v", err)
	}
	if deletedCount != 2 {
		t.Fatalf("expected 2 successfully deleted files reported even on partial failure, got %d", deletedCount)
	}
	if deletedBytes != 40 {
		t.Fatalf("expected 40 deleted bytes (a.bin + c.bin), got %d", deletedBytes)
	}
	if len(removed) != 2 {
		t.Fatalf("expected exactly a.bin and c.bin to be removed, got %#v", removed)
	}
}

func TestDeleteVerifiedModelFilesSucceedsWhenAllRemoved(t *testing.T) {
	oldRemove := removeModelFileInRoot
	t.Cleanup(func() { removeModelFileInRoot = oldRemove })

	modelDir := t.TempDir()
	writeTestFile(t, filepath.Join(modelDir, "a.bin"), "aaaaa")

	files, err := collectModelFiles(modelDir)
	if err != nil || len(files) != 1 {
		t.Fatalf("collect: %v %+v", err, files)
	}

	oldDir := addModelDirectoryPath
	addModelDirectoryPath = modelDir
	t.Cleanup(func() { addModelDirectoryPath = oldDir })

	var removed []string
	removeModelFileInRoot = func(_ *os.Root, name string) error {
		removed = append(removed, name)
		return nil
	}

	deletedCount, deletedBytes, _, err := deleteVerifiedModelFiles(files)
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}
	if deletedCount != 1 || deletedBytes != 5 {
		t.Fatalf("expected 1 file / 5 bytes deleted, got %d/%d", deletedCount, deletedBytes)
	}
	if len(removed) != 1 || removed[0] != "a.bin" {
		t.Fatalf("expected removeModelFileInRoot called with the root-relative scanned name, got %#v", removed)
	}
}

// deleting a symlinked entry removes the link only; the target (an HF blob)
// stays, and its size must not be reported as freed bytes.
func TestDeleteVerifiedModelFilesCountsSymlinksSeparately(t *testing.T) {
	cache := t.TempDir()
	repo := filepath.Join(cache, "models--owner--name")
	blob := filepath.Join(repo, "blobs", "sha-weights")
	writeTestFile(t, blob, "weights-bytes")
	snapshot := filepath.Join(repo, "snapshots", "rev")
	writeTestFile(t, filepath.Join(snapshot, "config.json"), "cfg")
	symlinkOrSkip(t, filepath.Join("..", "..", "blobs", "sha-weights"), filepath.Join(snapshot, "model.safetensors"))

	files, err := collectModelFiles(snapshot)
	if err != nil || len(files) != 2 {
		t.Fatalf("collect: %v %+v", err, files)
	}

	oldDir := addModelDirectoryPath
	addModelDirectoryPath = snapshot
	t.Cleanup(func() { addModelDirectoryPath = oldDir })

	var deletedCount, removedLinks int
	var deletedBytes int64
	_, stderr := captureStdStreams(t, func() {
		var delErr error
		deletedCount, deletedBytes, removedLinks, delErr = deleteVerifiedModelFiles(files)
		if delErr != nil {
			t.Fatalf("delete: %v", delErr)
		}
	})

	if deletedCount != 1 || deletedBytes != int64(len("cfg")) {
		t.Fatalf("only the regular file counts as deleted: got %d file(s), %d bytes", deletedCount, deletedBytes)
	}
	if removedLinks != 1 {
		t.Fatalf("expected 1 symlink removed, got %d", removedLinks)
	}
	if _, err := os.Lstat(filepath.Join(snapshot, "model.safetensors")); !os.IsNotExist(err) {
		t.Fatalf("the link should be removed, lstat err: %v", err)
	}
	got, readErr := os.ReadFile(blob) //nolint:gosec // G304: test-controlled temp path
	if readErr != nil || string(got) != "weights-bytes" {
		t.Fatalf("the link target must be kept: %q, %v", got, readErr)
	}
	if !strings.Contains(stderr, "deleted 1 verified model file(s) (3 bytes)") ||
		!strings.Contains(stderr, "removed 1 symlink(s) (targets kept)") {
		t.Fatalf("stderr should report files and symlinks separately, got %q", stderr)
	}
}

// an in-root link's target is itself a collected entry and is deleted by the
// same run, so the summary must not claim the target was kept.
func TestDeleteVerifiedModelFilesDoesNotClaimDeletedInternalTargetKept(t *testing.T) {
	root := t.TempDir()
	writeTestFile(t, filepath.Join(root, "real", "weights.bin"), "weights")
	symlinkOrSkip(t, filepath.Join("real", "weights.bin"), filepath.Join(root, "alias.bin"))

	files, err := collectModelFiles(root)
	if err != nil || len(files) != 2 {
		t.Fatalf("collect: %v %+v", err, files)
	}

	oldDir := addModelDirectoryPath
	addModelDirectoryPath = root
	t.Cleanup(func() { addModelDirectoryPath = oldDir })

	var removedLinks int
	_, stderr := captureStdStreams(t, func() {
		var delErr error
		_, _, removedLinks, delErr = deleteVerifiedModelFiles(files)
		if delErr != nil {
			t.Fatalf("delete: %v", delErr)
		}
	})

	if _, statErr := os.Lstat(filepath.Join(root, "real", "weights.bin")); !os.IsNotExist(statErr) {
		t.Fatalf("the in-root target is a collected entry and should be deleted, lstat err: %v", statErr)
	}
	if removedLinks != 1 {
		t.Fatalf("expected 1 symlink removed, got %d", removedLinks)
	}
	if strings.Contains(stderr, "targets kept") || strings.Contains(stderr, "target(s) kept") {
		t.Fatalf("stderr must not claim a deleted target was kept, got %q", stderr)
	}
	if !strings.Contains(stderr, "removed 1 symlink(s)") {
		t.Fatalf("stderr should still report the removed link, got %q", stderr)
	}
}

// with one HF-style link into blobs/ (kept) and one in-root link whose target is
// deleted, only the surviving target is reported.
func TestDeleteVerifiedModelFilesCountsOnlySurvivingTargetsAsKept(t *testing.T) {
	cache := t.TempDir()
	repo := filepath.Join(cache, "models--owner--name")
	writeTestFile(t, filepath.Join(repo, "blobs", "sha"), "blob")
	snapshot := filepath.Join(repo, "snapshots", "rev")
	writeTestFile(t, filepath.Join(snapshot, "real.bin"), "real")
	symlinkOrSkip(t, filepath.Join("..", "..", "blobs", "sha"), filepath.Join(snapshot, "hf.bin"))
	symlinkOrSkip(t, "real.bin", filepath.Join(snapshot, "internal.bin"))

	files, err := collectModelFiles(snapshot)
	if err != nil || len(files) != 3 {
		t.Fatalf("collect: %v %+v", err, files)
	}

	oldDir := addModelDirectoryPath
	addModelDirectoryPath = snapshot
	t.Cleanup(func() { addModelDirectoryPath = oldDir })

	_, stderr := captureStdStreams(t, func() {
		if _, _, _, delErr := deleteVerifiedModelFiles(files); delErr != nil {
			t.Fatalf("delete: %v", delErr)
		}
	})
	if !strings.Contains(stderr, "removed 2 symlink(s) (1 target(s) kept)") {
		t.Fatalf("expected only the surviving blob target to be reported kept, got %q", stderr)
	}
}

// a subdirectory swapped for a symlink between the scan and the post-upload
// delete must not redirect the removal outside --model-path: the removal is
// refused by the containment root and the file outside survives.
func TestDeleteVerifiedModelFilesRefusesAncestorSwap(t *testing.T) {
	modelDir := t.TempDir()
	sub := filepath.Join(modelDir, "sub")
	writeTestFile(t, filepath.Join(sub, "weights.bin"), "weights")
	outside := t.TempDir()
	outsideWeights := filepath.Join(outside, "weights.bin")
	writeTestFile(t, outsideWeights, "do-not-touch")

	files, err := collectModelFiles(modelDir)
	if err != nil || len(files) != 1 {
		t.Fatalf("collect: %v %+v", err, files)
	}

	oldDir := addModelDirectoryPath
	addModelDirectoryPath = modelDir
	t.Cleanup(func() { addModelDirectoryPath = oldDir })

	// the swap window: `sub` becomes a symlink out of --model-path
	aside := modelDir + ".aside"
	if err := os.Rename(sub, aside); err != nil {
		t.Fatalf("rename sub aside: %v", err)
	}
	symlinkOrSkip(t, outside, sub)

	deletedCount, _, _, delErr := deleteVerifiedModelFiles(files)

	if delErr == nil {
		t.Fatal("expected the delete to refuse the swapped ancestor")
	}
	if !strings.Contains(delErr.Error(), "failed to delete 1 of 1 model file(s)") {
		t.Fatalf("expected the partial-failure summary to name the refused file, got %v", delErr)
	}
	if deletedCount != 0 {
		t.Fatalf("nothing may be deleted through the swapped ancestor, got %d", deletedCount)
	}
	assertFileContent(t, outsideWeights, "do-not-touch")
	assertFileContent(t, filepath.Join(aside, "weights.bin"), "weights")
}

// --model-path itself swapped for a symlink after the scan is refused by the
// recorded directory identity, not re-resolved and emptied.
func TestDeleteVerifiedModelFilesRefusesModelDirSwap(t *testing.T) {
	modelDir := t.TempDir()
	writeTestFile(t, filepath.Join(modelDir, "weights.bin"), "weights")
	outside := t.TempDir()
	outsideWeights := filepath.Join(outside, "weights.bin")
	writeTestFile(t, outsideWeights, "do-not-touch")

	files, err := collectModelFiles(modelDir)
	if err != nil || len(files) != 1 {
		t.Fatalf("collect: %v %+v", err, files)
	}

	oldDir := addModelDirectoryPath
	addModelDirectoryPath = modelDir
	t.Cleanup(func() { addModelDirectoryPath = oldDir })

	aside := modelDir + ".aside"
	if err := os.Rename(modelDir, aside); err != nil {
		t.Fatalf("rename model dir aside: %v", err)
	}
	symlinkOrSkip(t, outside, modelDir)

	deletedCount, _, _, delErr := deleteVerifiedModelFiles(files)

	if delErr == nil {
		t.Fatal("expected the delete to refuse the swapped model directory")
	}
	if !strings.Contains(delErr.Error(), "changed since it was scanned") {
		t.Fatalf("expected the swap refusal to name the changed directory, got %v", delErr)
	}
	if deletedCount != 0 {
		t.Fatalf("nothing may be deleted through the swapped model directory, got %d", deletedCount)
	}
	assertFileContent(t, outsideWeights, "do-not-touch")
	assertFileContent(t, filepath.Join(aside, "weights.bin"), "weights")
}

// two HF-style aliases to the same surviving blob and one in-root link whose
// target is deleted in the run: the blob is ONE distinct surviving target and
// must be counted once, not once per alias.
func TestDeleteVerifiedModelFilesCountsDistinctSurvivingTargets(t *testing.T) {
	cache := t.TempDir()
	repo := filepath.Join(cache, "models--owner--name")
	writeTestFile(t, filepath.Join(repo, "blobs", "sha"), "blob")
	snapshot := filepath.Join(repo, "snapshots", "rev")
	writeTestFile(t, filepath.Join(snapshot, "real.bin"), "real")
	symlinkOrSkip(t, filepath.Join("..", "..", "blobs", "sha"), filepath.Join(snapshot, "hf1.bin"))
	symlinkOrSkip(t, filepath.Join("..", "..", "blobs", "sha"), filepath.Join(snapshot, "hf2.bin"))
	symlinkOrSkip(t, "real.bin", filepath.Join(snapshot, "internal.bin"))

	files, err := collectModelFiles(snapshot)
	if err != nil || len(files) != 4 {
		t.Fatalf("collect: %v %+v", err, files)
	}

	oldDir := addModelDirectoryPath
	addModelDirectoryPath = snapshot
	t.Cleanup(func() { addModelDirectoryPath = oldDir })

	_, stderr := captureStdStreams(t, func() {
		if _, _, _, delErr := deleteVerifiedModelFiles(files); delErr != nil {
			t.Fatalf("delete: %v", delErr)
		}
	})
	if !strings.Contains(stderr, "removed 3 symlink(s) (1 target(s) kept)") {
		t.Fatalf("expected the single distinct surviving target reported once, got %q", stderr)
	}
}

// --model-path replaced by a real directory with same-named files after the
// scan: the directory identity was pinned at scan time, so the replacement is
// not mistaken for the scanned directory (a delayed os.SameFile would compare
// the replacement to itself) and nothing inside it is deleted.
func TestDeleteVerifiedModelFilesRefusesReplacedRootDirectory(t *testing.T) {
	modelDir := t.TempDir()
	writeTestFile(t, filepath.Join(modelDir, "weights.bin"), "weights")

	files, err := collectModelFiles(modelDir)
	if err != nil || len(files) != 1 {
		t.Fatalf("collect: %v %+v", err, files)
	}

	oldDir := addModelDirectoryPath
	addModelDirectoryPath = modelDir
	t.Cleanup(func() { addModelDirectoryPath = oldDir })

	aside := modelDir + ".aside"
	if err := os.Rename(modelDir, aside); err != nil {
		t.Fatalf("rename model dir aside: %v", err)
	}
	writeTestFile(t, filepath.Join(modelDir, "weights.bin"), "do-not-touch")

	deletedCount, _, _, delErr := deleteVerifiedModelFiles(files)
	if delErr == nil || !strings.Contains(delErr.Error(), "changed since it was scanned") {
		t.Fatalf("expected the replaced root directory to be refused, got %v", delErr)
	}
	if deletedCount != 0 {
		t.Fatalf("nothing may be deleted from the replaced directory, got %d", deletedCount)
	}
	assertFileContent(t, filepath.Join(modelDir, "weights.bin"), "do-not-touch")
	assertFileContent(t, filepath.Join(aside, "weights.bin"), "weights")
}

// a same-named file renamed over a scanned one in the wait between the upload
// and the delete (a training job writing a new checkpoint) was never uploaded:
// the delete skips it with a failure and the replacement survives.
func TestDeleteVerifiedModelFilesSkipsRenamedOverFile(t *testing.T) {
	modelDir := t.TempDir()
	weights := filepath.Join(modelDir, "weights.bin")
	writeTestFile(t, weights, "weights")

	files, err := collectModelFiles(modelDir)
	if err != nil || len(files) != 1 {
		t.Fatalf("collect: %v %+v", err, files)
	}

	oldDir := addModelDirectoryPath
	addModelDirectoryPath = modelDir
	t.Cleanup(func() { addModelDirectoryPath = oldDir })

	replacement := filepath.Join(modelDir, "weights.bin.new")
	writeTestFile(t, replacement, "newer weights never uploaded")
	if err := os.Rename(replacement, weights); err != nil {
		t.Fatalf("rename over: %v", err)
	}

	deletedCount, _, _, delErr := deleteVerifiedModelFiles(files)
	if delErr == nil || !strings.Contains(delErr.Error(), "changed since the model directory was scanned") {
		t.Fatalf("expected the rename-over to be refused, got %v", delErr)
	}
	if deletedCount != 0 {
		t.Fatalf("a replaced file must not be deleted, got %d", deletedCount)
	}
	assertFileContent(t, weights, "newer weights never uploaded")
}

// an ancestor directory replaced by a real, same-named directory between the
// upload and the delete: the entries inside were never scanned or uploaded,
// so they survive and the delete reports a failure for each.
func TestDeleteVerifiedModelFilesSkipsReplacedAncestorDirectory(t *testing.T) {
	modelDir := t.TempDir()
	sub := filepath.Join(modelDir, "sub")
	writeTestFile(t, filepath.Join(sub, "weights.bin"), "weights")

	files, err := collectModelFiles(modelDir)
	if err != nil || len(files) != 1 {
		t.Fatalf("collect: %v %+v", err, files)
	}

	oldDir := addModelDirectoryPath
	addModelDirectoryPath = modelDir
	t.Cleanup(func() { addModelDirectoryPath = oldDir })

	aside := modelDir + ".aside"
	if err := os.Rename(sub, aside); err != nil {
		t.Fatalf("rename sub aside: %v", err)
	}
	// same relative path, different file that was never uploaded.
	writeTestFile(t, filepath.Join(sub, "weights.bin"), "do-not-touch")

	deletedCount, _, _, delErr := deleteVerifiedModelFiles(files)
	if delErr == nil || !strings.Contains(delErr.Error(), "changed since the model directory was scanned") {
		t.Fatalf("expected the entry beneath a replaced directory to be refused, got %v", delErr)
	}
	if deletedCount != 0 {
		t.Fatalf("nothing may be deleted beneath a replaced directory, got %d", deletedCount)
	}
	assertFileContent(t, filepath.Join(sub, "weights.bin"), "do-not-touch")
	assertFileContent(t, filepath.Join(aside, "weights.bin"), "weights")
}

// a symlink entry replaced by a regular file (a re-download with --local-dir)
// is not the scanned link: it is skipped and the new file survives.
func TestDeleteVerifiedModelFilesSkipsLinkReplacedByRegularFile(t *testing.T) {
	cache := t.TempDir()
	repo := filepath.Join(cache, "models--owner--name")
	blob := filepath.Join(repo, "blobs", "sha")
	writeTestFile(t, blob, "blob")
	snapshot := filepath.Join(repo, "snapshots", "rev")
	link := filepath.Join(snapshot, "model.safetensors")
	symlinkOrSkip(t, filepath.Join("..", "..", "blobs", "sha"), link)

	files, err := collectModelFiles(snapshot)
	if err != nil || len(files) != 1 {
		t.Fatalf("collect: %v %+v", err, files)
	}

	oldDir := addModelDirectoryPath
	addModelDirectoryPath = snapshot
	t.Cleanup(func() { addModelDirectoryPath = oldDir })

	if err := os.Remove(link); err != nil {
		t.Fatalf("remove link: %v", err)
	}
	writeTestFile(t, link, "downloaded, never uploaded")

	deletedCount, _, removedLinks, delErr := deleteVerifiedModelFiles(files)
	if delErr == nil || !strings.Contains(delErr.Error(), "changed since the model directory was scanned") {
		t.Fatalf("expected the replaced link to be refused, got %v", delErr)
	}
	if deletedCount != 0 || removedLinks != 0 {
		t.Fatalf("a replaced link must not be deleted, got files=%d links=%d", deletedCount, removedLinks)
	}
	assertFileContent(t, link, "downloaded, never uploaded")
	assertFileContent(t, blob, "blob")
}

// a checkpoint rewritten IN PLACE (truncate + write, same inode — how
// torch.save and safetensors save_file save) keeps its identity but is not
// the uploaded file: size or mtime must also match for deletion.
func TestDeleteVerifiedModelFilesSkipsInPlaceRewrite(t *testing.T) {
	setup := func(t *testing.T) (string, []modelFile) {
		t.Helper()
		modelDir := t.TempDir()
		weights := filepath.Join(modelDir, "weights.bin")
		writeTestFile(t, weights, "weights")
		files, err := collectModelFiles(modelDir)
		if err != nil || len(files) != 1 {
			t.Fatalf("collect: %v %+v", err, files)
		}
		oldDir := addModelDirectoryPath
		addModelDirectoryPath = modelDir
		t.Cleanup(func() { addModelDirectoryPath = oldDir })
		return weights, files
	}

	t.Run("size changed", func(t *testing.T) {
		weights, files := setup(t)
		scannedMtime := files[0].info.ModTime()
		writeTestFile(t, weights, "rewritten and longer, never uploaded")
		// pin the size half alone: the rewrite also bumps mtime, so restore the
		// scan-time mtime. Removing the size comparison must now delete this
		// file and fail the survival assertion below.
		if err := os.Chtimes(weights, scannedMtime, scannedMtime); err != nil {
			t.Fatalf("chtimes: %v", err)
		}

		deletedCount, _, _, delErr := deleteVerifiedModelFiles(files)
		if delErr == nil || !strings.Contains(delErr.Error(), "its contents changed since the model directory was scanned") {
			t.Fatalf("expected the in-place rewrite to be refused, got %v", delErr)
		}
		if deletedCount != 0 {
			t.Fatalf("a rewritten file must not be deleted, got %d", deletedCount)
		}
		assertFileContent(t, weights, "rewritten and longer, never uploaded")
	})

	t.Run("same size, mtime changed", func(t *testing.T) {
		weights, files := setup(t)
		writeTestFile(t, weights, "CHANGED")
		future := time.Now().Add(2 * time.Hour)
		if err := os.Chtimes(weights, future, future); err != nil {
			t.Fatalf("chtimes: %v", err)
		}

		deletedCount, _, _, delErr := deleteVerifiedModelFiles(files)
		if delErr == nil || !strings.Contains(delErr.Error(), "its contents changed since the model directory was scanned") {
			t.Fatalf("expected the in-place rewrite to be refused, got %v", delErr)
		}
		if deletedCount != 0 {
			t.Fatalf("a rewritten file must not be deleted, got %d", deletedCount)
		}
		assertFileContent(t, weights, "CHANGED")
	})
}

func assertFileContent(t *testing.T, path, want string) {
	t.Helper()
	got, err := os.ReadFile(path) //nolint:gosec // G304: test-controlled temp path
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	if string(got) != want {
		t.Fatalf("%s = %q, want %q", path, got, want)
	}
}
