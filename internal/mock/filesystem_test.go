package mock_test

import (
	"context"
	"crypto/md5"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"errors"
	"io"
	goPath "path"
	"testing"

	"github.com/nikolalohinski/free-go/client"
	"github.com/nikolalohinski/free-go/types"
	"github.com/nikolalohinski/terraform-provider-freebox/internal/mock"
)

func TestFilesystemDirectoriesListAndPathNormalization(t *testing.T) {
	ctx := context.Background()
	c := mock.New()

	// Create nested directories under /Freebox.
	created, err := c.CreateDirectory(ctx, "/Freebox", "VMs")
	if err != nil || created != "/Freebox/VMs" {
		t.Fatalf("CreateDirectory: got %q, %v", created, err)
	}
	// Duplicate returns ErrDestinationConflict.
	if _, err := c.CreateDirectory(ctx, "/Freebox", "VMs"); !errors.Is(err, client.ErrDestinationConflict) {
		t.Fatalf("expected ErrDestinationConflict, got %v", err)
	}
	// Missing parent returns ErrPathNotFound.
	if _, err := c.CreateDirectory(ctx, "/Freebox/does-not-exist", "child"); !errors.Is(err, client.ErrPathNotFound) {
		t.Fatalf("expected ErrPathNotFound for missing parent, got %v", err)
	}

	// Path normalization: with and without leading slash resolve to same entry,
	// and Path / path.Join(Parent, Name) match the cleaned request path.
	c.SeedFile("/Freebox/VMs/notes.txt", []byte("hello"), "text/plain")
	for _, reqPath := range []string{"/Freebox/VMs/notes.txt", "Freebox/VMs/notes.txt"} {
		info, err := c.GetFileInfo(ctx, reqPath)
		if err != nil {
			t.Fatalf("GetFileInfo(%q): %v", reqPath, err)
		}
		if string(info.Path) != reqPath {
			t.Fatalf("Path mismatch for %q: got %q", reqPath, info.Path)
		}
		if joined := goPath.Join(string(info.Parent), info.Name); joined != reqPath {
			t.Fatalf("Join(Parent, Name) mismatch for %q: got %q", reqPath, joined)
		}
		if info.Type != types.FileTypeFile || info.SizeBytes != 5 {
			t.Fatalf("unexpected FileInfo: %+v", info)
		}
	}

	// Non-directory parent fails CreateDirectory.
	if _, err := c.CreateDirectory(ctx, "/Freebox/VMs/notes.txt", "sub"); !errors.Is(err, client.ErrPathNotFound) {
		t.Fatalf("expected ErrPathNotFound for file parent, got %v", err)
	}

	// ListFiles returns only direct children, sorted, excluding self and grandchildren.
	c.SeedDirectory("/Freebox/VMs/sub")
	c.SeedFile("/Freebox/VMs/sub/deep.bin", []byte{1, 2, 3}, "")
	children, err := c.ListFiles(ctx, "/Freebox/VMs")
	if err != nil {
		t.Fatalf("ListFiles: %v", err)
	}
	if len(children) != 2 || children[0].Name != "notes.txt" || children[1].Name != "sub" {
		t.Fatalf("unexpected ListFiles result: %+v", children)
	}
	if _, err := c.ListFiles(ctx, "/Freebox/missing"); !errors.Is(err, client.ErrPathNotFound) {
		t.Fatalf("expected ErrPathNotFound for missing dir, got %v", err)
	}
	if _, err := c.ListFiles(ctx, "/Freebox/VMs/notes.txt"); !errors.Is(err, client.ErrPathNotFound) {
		t.Fatalf("expected ErrPathNotFound when listing a file, got %v", err)
	}

	// GetFile returns a safe copy of bytes.
	f, err := c.GetFile(ctx, "Freebox/VMs/notes.txt")
	if err != nil {
		t.Fatalf("GetFile: %v", err)
	}
	body, err := io.ReadAll(f.Content)
	if err != nil || string(body) != "hello" || f.FileName != "notes.txt" {
		t.Fatalf("unexpected GetFile content: %q, %q, %v", string(body), f.FileName, err)
	}
	if _, err := c.GetFile(ctx, "/Freebox/VMs"); !errors.Is(err, client.ErrPathNotFound) {
		t.Fatalf("expected ErrPathNotFound for directory GetFile, got %v", err)
	}
}

func TestFilesystemMoveCopyRemoveAndExtract(t *testing.T) {
	ctx := context.Background()
	c := mock.New()

	c.SeedDirectory("/Freebox/src")
	c.SeedFile("/Freebox/src/a.txt", []byte("alpha"), "text/plain")
	c.SeedVirtualDisk("/Freebox/src/disk.qcow2", types.VirtualDiskInfo{
		Type:        types.QCow2Disk,
		VirtualSize: 1024 * 1024,
		ActualSize:  196608,
	})

	// Recursive directory copy keeps source and duplicates subtree + virtual disk metadata.
	copyTask, err := c.CopyFiles(ctx, []string{"/Freebox/src"}, "/Freebox/copied", types.FileCopyModeOverwrite)
	if err != nil || copyTask.State != types.FileTaskStateDone {
		t.Fatalf("CopyFiles: %+v, %v", copyTask, err)
	}
	if _, err := c.GetFileInfo(ctx, "/Freebox/copied/a.txt"); err != nil {
		t.Fatalf("expected copied child file: %v", err)
	}
	if vd, err := c.GetVirtualDiskInfo(ctx, "/Freebox/copied/disk.qcow2"); err != nil || vd.VirtualSize != 1024*1024 {
		t.Fatalf("expected copied virtual disk metadata: %+v, %v", vd, err)
	}

	// Copy with skip mode preserves existing destination content.
	c.SeedFile("/Freebox/copied/a.txt", []byte("existing"), "text/plain")
	if task, err := c.CopyFiles(ctx, []string{"/Freebox/src/a.txt"}, "/Freebox/copied/a.txt", types.FileCopyModeSkip); err != nil || task.State != types.FileTaskStateDone {
		t.Fatalf("CopyFiles skip: %+v, %v", task, err)
	}
	f, err := c.GetFile(ctx, "/Freebox/copied/a.txt")
	if err != nil {
		t.Fatalf("GetFile after skip: %v", err)
	}
	data, err := io.ReadAll(f.Content)
	if err != nil {
		t.Fatalf("ReadAll after skip: %v", err)
	}
	if string(data) != "existing" {
		t.Fatalf("expected skip mode to preserve existing file, got %q", string(data))
	}

	// Copy with both mode creates a suffixed copy.
	if task, err := c.CopyFiles(ctx, []string{"/Freebox/src/a.txt"}, "/Freebox/copied/a.txt", types.FileCopyModeBoth); err != nil || task.State != types.FileTaskStateDone {
		t.Fatalf("CopyFiles both: %+v, %v", task, err)
	}
	if _, err := c.GetFileInfo(ctx, "/Freebox/copied/a_copy.txt"); err != nil {
		t.Fatalf("expected suffixed copy /Freebox/copied/a_copy.txt: %v", err)
	}

	// Recursive directory move removes source subtree and re-parents virtual disk metadata.
	moveTask, err := c.MoveFiles(ctx, []string{"/Freebox/src"}, "/Freebox/moved", types.FileMoveModeOverwrite)
	if err != nil || moveTask.State != types.FileTaskStateDone {
		t.Fatalf("MoveFiles: %+v, %v", moveTask, err)
	}
	if _, err := c.GetFileInfo(ctx, "/Freebox/src/a.txt"); !errors.Is(err, client.ErrPathNotFound) {
		t.Fatalf("expected source removed after move, got %v", err)
	}
	if _, err := c.GetVirtualDiskInfo(ctx, "/Freebox/moved/disk.qcow2"); err != nil {
		t.Fatalf("expected moved virtual disk metadata: %v", err)
	}

	// Missing source produces a failed task with FileTaskErrorFileNotFound.
	missingTask, err := c.MoveFiles(ctx, []string{"/Freebox/nope"}, "/Freebox/dst", types.FileMoveModeOverwrite)
	if err != nil || missingTask.State != types.FileTaskStateFailed || missingTask.Error != types.FileTaskErrorFileNotFound {
		t.Fatalf("expected failed missing move task, got %+v, %v", missingTask, err)
	}

	// ExtractFile creates extracted output, respects Overwrite and DeleteArchive.
	c.SeedFile("/Freebox/archive.tar.gz", []byte("archive-bytes"), "application/gzip")
	extTask, err := c.ExtractFile(ctx, types.ExtractFilePayload{
		Src:       types.Base64Path("/Freebox/archive.tar.gz"),
		Dst:       types.Base64Path("/Freebox/out"),
		Overwrite: false,
	})
	if err != nil || extTask.State != types.FileTaskStateDone {
		t.Fatalf("ExtractFile: %+v, %v", extTask, err)
	}
	if _, err := c.GetFileInfo(ctx, "/Freebox/out/archive.tar"); err != nil {
		t.Fatalf("expected extracted file /Freebox/out/archive.tar: %v", err)
	}
	extConflict, err := c.ExtractFile(ctx, types.ExtractFilePayload{
		Src:       types.Base64Path("/Freebox/archive.tar.gz"),
		Dst:       types.Base64Path("/Freebox/out"),
		Overwrite: false,
	})
	if err != nil || extConflict.State != types.FileTaskStateFailed || extConflict.Error != types.FileTaskErrorFileExists {
		t.Fatalf("expected extract conflict failure, got %+v, %v", extConflict, err)
	}
	extDelete, err := c.ExtractFile(ctx, types.ExtractFilePayload{
		Src:           types.Base64Path("/Freebox/archive.tar.gz"),
		Dst:           types.Base64Path("/Freebox/out"),
		Overwrite:     true,
		DeleteArchive: true,
	})
	if err != nil || extDelete.State != types.FileTaskStateDone {
		t.Fatalf("ExtractFile overwrite+delete: %+v, %v", extDelete, err)
	}
	if _, err := c.GetFileInfo(ctx, "/Freebox/archive.tar.gz"); !errors.Is(err, client.ErrPathNotFound) {
		t.Fatalf("expected archive removed when DeleteArchive=true, got %v", err)
	}

	// RemoveFiles removes subtrees and records task lifecycle.
	rmTask, err := c.RemoveFiles(ctx, []string{"/Freebox/moved"})
	if err != nil || rmTask.State != types.FileTaskStateDone {
		t.Fatalf("RemoveFiles: %+v, %v", rmTask, err)
	}
	if _, err := c.GetFileInfo(ctx, "/Freebox/moved/a.txt"); !errors.Is(err, client.ErrPathNotFound) {
		t.Fatalf("expected subtree removed, got %v", err)
	}

	// Filesystem task list/get/update/delete.
	tasks, err := c.ListFileSystemTasks(ctx)
	if err != nil || len(tasks) == 0 {
		t.Fatalf("ListFileSystemTasks: %d, %v", len(tasks), err)
	}
	updated, err := c.UpdateFileSystemTask(ctx, rmTask.ID, types.FileSytemTaskUpdate{State: types.FileTaskStatePaused})
	if err != nil || updated.State != types.FileTaskStatePaused {
		t.Fatalf("UpdateFileSystemTask: %+v, %v", updated, err)
	}
	if err := c.DeleteFileSystemTask(ctx, rmTask.ID); err != nil {
		t.Fatalf("DeleteFileSystemTask: %v", err)
	}
	if _, err := c.GetFileSystemTask(ctx, rmTask.ID); !errors.Is(err, client.ErrTaskNotFound) {
		t.Fatalf("expected ErrTaskNotFound after delete, got %v", err)
	}
}

func TestFilesystemHashing(t *testing.T) {
	ctx := context.Background()
	c := mock.New()

	payload := []byte("freebox-mock-hash-content")
	c.SeedFile("/Freebox/sample.bin", payload, "application/octet-stream")

	md5Sum := md5.Sum(payload)
	sha1Sum := sha1.Sum(payload)
	sha256Sum := sha256.Sum256(payload)
	sha512Sum := sha512.Sum512(payload)

	cases := []struct {
		hashType types.HashType
		expected string
	}{
		{types.HashTypeMD5, hex.EncodeToString(md5Sum[:])},
		{types.HashTypeSHA1, hex.EncodeToString(sha1Sum[:])},
		{types.HashTypeSHA256, hex.EncodeToString(sha256Sum[:])},
		{types.HashTypeSHA512, hex.EncodeToString(sha512Sum[:])},
	}

	for _, tc := range cases {
		task, err := c.AddHashFileTask(ctx, types.HashPayload{
			HashType: tc.hashType,
			Path:     types.Base64Path("/Freebox/sample.bin"),
		})
		if err != nil || task.State != types.FileTaskStateDone {
			t.Fatalf("AddHashFileTask(%s): %+v, %v", tc.hashType, task, err)
		}
		got, err := c.GetHashResult(ctx, task.ID)
		if err != nil {
			t.Fatalf("GetHashResult(%s): %v", tc.hashType, err)
		}
		if got != tc.expected {
			t.Fatalf("hash %s mismatch: got %q, want %q", tc.hashType, got, tc.expected)
		}
	}

	// Missing file produces a failed task with FileTaskErrorFileNotFound.
	missingTask, err := c.AddHashFileTask(ctx, types.HashPayload{
		HashType: types.HashTypeSHA256,
		Path:     types.Base64Path("/Freebox/missing.bin"),
	})
	if err != nil || missingTask.State != types.FileTaskStateFailed || missingTask.Error != types.FileTaskErrorFileNotFound {
		t.Fatalf("expected failed hash task for missing file, got %+v, %v", missingTask, err)
	}
	if _, err := c.GetHashResult(ctx, missingTask.ID); !errors.Is(err, client.ErrTaskNotFound) {
		t.Fatalf("expected ErrTaskNotFound for failed hash task, got %v", err)
	}

	// Unknown hash type produces FileTaskErrorUnknownHashType.
	unknownTask, err := c.AddHashFileTask(ctx, types.HashPayload{
		HashType: types.HashType("crc32"),
		Path:     types.Base64Path("/Freebox/sample.bin"),
	})
	if err != nil || unknownTask.State != types.FileTaskStateFailed || unknownTask.Error != types.FileTaskErrorUnknownHashType {
		t.Fatalf("expected failed hash task for unknown algorithm, got %+v, %v", unknownTask, err)
	}
}

func TestDownloadsAndUploads(t *testing.T) {
	ctx := context.Background()
	c := mock.New()

	// Download configuration round-trip.
	dlCfg, err := c.GetDownloadConfiguration(ctx)
	if err != nil || dlCfg.DownloadDir == "" {
		t.Fatalf("GetDownloadConfiguration: %+v, %v", dlCfg, err)
	}
	dlCfg.MaxDownloadingTasks = 10
	updatedCfg, err := c.UpdateDownloadConfiguration(ctx, dlCfg)
	if err != nil || updatedCfg.MaxDownloadingTasks != 10 {
		t.Fatalf("UpdateDownloadConfiguration: %+v, %v", updatedCfg, err)
	}

	// Validation: filename or hash rejected with multiple URLs or recursive.
	if _, err := c.AddDownloadTask(ctx, types.DownloadRequest{
		DownloadURLs: []string{"https://a.test/1", "https://a.test/2"},
		Filename:     "out.bin",
	}); err == nil {
		t.Fatalf("expected error for filename with multiple URLs")
	}
	if _, err := c.AddDownloadTask(ctx, types.DownloadRequest{
		DownloadURLs: []string{"https://a.test/1"},
		Hash:         "sha256:abc",
		Recursive:    true,
	}); err == nil {
		t.Fatalf("expected error for hash with recursive download")
	}

	// Seeded URL with valid hash succeeds and writes file.
	content := []byte("downloaded-iso-bytes")
	sum := sha256.Sum256(content)
	goodHash := "sha256:" + hex.EncodeToString(sum[:])
	c.SeedDownloadURL("https://example.test/image.iso", content)

	taskID, err := c.AddDownloadTask(ctx, types.DownloadRequest{
		DownloadURLs:      []string{"https://example.test/image.iso"},
		DownloadDirectory: "/Freebox/Downloads",
		Filename:          "ubuntu.iso",
		Hash:              goodHash,
	})
	if err != nil {
		t.Fatalf("AddDownloadTask: %v", err)
	}
	task, err := c.GetDownloadTask(ctx, taskID)
	if err != nil || task.Status != types.DownloadTaskStatusDone || task.SizeBytes != int64(len(content)) {
		t.Fatalf("unexpected download task: %+v, %v", task, err)
	}
	if _, err := c.GetFileInfo(ctx, "/Freebox/Downloads/ubuntu.iso"); err != nil {
		t.Fatalf("expected downloaded file to exist: %v", err)
	}

	// Bad hash creates error task with DownloadTaskErrorBadHash without writing file.
	badID, err := c.AddDownloadTask(ctx, types.DownloadRequest{
		DownloadURLs:      []string{"https://example.test/image.iso"},
		DownloadDirectory: "/Freebox/Downloads",
		Filename:          "corrupt.iso",
		Hash:              "sha256:0000000000000000000000000000000000000000000000000000000000000000",
	})
	if err != nil {
		t.Fatalf("AddDownloadTask bad hash: %v", err)
	}
	badTask, err := c.GetDownloadTask(ctx, badID)
	if err != nil || badTask.Status != types.DownloadTaskStatusError || badTask.Error != types.DownloadTaskErrorBadHash {
		t.Fatalf("expected bad hash task, got %+v, %v", badTask, err)
	}
	if _, err := c.GetFileInfo(ctx, "/Freebox/Downloads/corrupt.iso"); !errors.Is(err, client.ErrPathNotFound) {
		t.Fatalf("expected corrupt file not to be written, got %v", err)
	}

	// UpdateDownloadTask, ListDownloadTasks, Delete vs Erase.
	if err := c.UpdateDownloadTask(ctx, taskID, types.DownloadTaskUpdate{
		Status:     types.DownloadTaskStatusStopped,
		IOPriority: types.DownloadTaskIOPriorityHigh,
	}); err != nil {
		t.Fatalf("UpdateDownloadTask: %v", err)
	}
	dlList, err := c.ListDownloadTasks(ctx)
	if err != nil || len(dlList) != 2 {
		t.Fatalf("ListDownloadTasks: %d, %v", len(dlList), err)
	}
	if err := c.DeleteDownloadTask(ctx, badID); err != nil {
		t.Fatalf("DeleteDownloadTask: %v", err)
	}
	if err := c.EraseDownloadTask(ctx, taskID); err != nil {
		t.Fatalf("EraseDownloadTask: %v", err)
	}
	if _, err := c.GetFileInfo(ctx, "/Freebox/Downloads/ubuntu.iso"); !errors.Is(err, client.ErrPathNotFound) {
		t.Fatalf("expected EraseDownloadTask to remove file, got %v", err)
	}
	if _, err := c.GetDownloadTask(ctx, taskID); !errors.Is(err, client.ErrTaskNotFound) {
		t.Fatalf("expected ErrTaskNotFound after erase, got %v", err)
	}

	// Uploads: complete on write >= size (before Close), CancelUploadTask succeeds on done.
	upBytes := []byte("uploaded-payload")
	writer, upID, err := c.FileUploadStart(ctx, types.FileUploadStartActionInput{
		Size:     len(upBytes),
		Dirname:  types.Base64Path("/Freebox/Uploads"),
		Filename: "hello.txt",
		Force:    types.FileUploadStartActionForceOverwrite,
	})
	if err != nil {
		t.Fatalf("FileUploadStart: %v", err)
	}
	if _, err := writer.Write(upBytes); err != nil {
		t.Fatalf("upload Write: %v", err)
	}
	upTask, err := c.GetUploadTask(ctx, upID)
	if err != nil || upTask.Status != types.UploadTaskStatusDone || upTask.Uploaded != int64(len(upBytes)) {
		t.Fatalf("expected upload done after writing full size, got %+v, %v", upTask, err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("upload Close: %v", err)
	}
	if err := c.CancelUploadTask(ctx, upID); err != nil {
		t.Fatalf("CancelUploadTask on done task should succeed: %v", err)
	}

	// ForceMissing fails when file already exists.
	if _, _, err := c.FileUploadStart(ctx, types.FileUploadStartActionInput{
		Size:     4,
		Dirname:  types.Base64Path("/Freebox/Uploads"),
		Filename: "hello.txt",
		Force:    types.FileUploadStartActionForceMissing,
	}); !errors.Is(err, client.ErrDestinationConflict) {
		t.Fatalf("expected ErrDestinationConflict on ForceMissing, got %v", err)
	}

	// Early close on partial upload marks task Cancelled.
	partialWriter, partialID, err := c.FileUploadStart(ctx, types.FileUploadStartActionInput{
		Size:     100,
		Dirname:  types.Base64Path("/Freebox/Uploads"),
		Filename: "partial.txt",
		Force:    types.FileUploadStartActionForceOverwrite,
	})
	if err != nil {
		t.Fatalf("FileUploadStart partial: %v", err)
	}
	if _, err := partialWriter.Write([]byte("short")); err != nil {
		t.Fatalf("partial Write: %v", err)
	}
	if err := partialWriter.Close(); err != nil {
		t.Fatalf("partial Close: %v", err)
	}
	partialTask, err := c.GetUploadTask(ctx, partialID)
	if err != nil || partialTask.Status != types.UploadTaskStatusCancelled {
		t.Fatalf("expected canceled partial upload, got %+v, %v", partialTask, err)
	}

	// CleanUploadTasks removes done/canceled tasks while keeping in-progress ones.
	_, inProgID, err := c.FileUploadStart(ctx, types.FileUploadStartActionInput{
		Size:     100,
		Dirname:  types.Base64Path("/Freebox/Uploads"),
		Filename: "inprog.txt",
		Force:    types.FileUploadStartActionForceOverwrite,
	})
	if err != nil {
		t.Fatalf("FileUploadStart in-progress: %v", err)
	}
	if err := c.CleanUploadTasks(ctx); err != nil {
		t.Fatalf("CleanUploadTasks: %v", err)
	}
	remaining, err := c.ListUploadTasks(ctx)
	if err != nil || len(remaining) != 1 || remaining[0].ID != inProgID {
		t.Fatalf("expected only in-progress task after CleanUploadTasks, got %+v, %v", remaining, err)
	}
	if err := c.DeleteUploadTask(ctx, inProgID); err != nil {
		t.Fatalf("DeleteUploadTask: %v", err)
	}
	if _, err := c.GetUploadTask(ctx, inProgID); !errors.Is(err, client.ErrTaskNotFound) {
		t.Fatalf("expected ErrTaskNotFound after DeleteUploadTask, got %v", err)
	}
}

func TestFilesystemOverlappingAncestorDescendantRejected(t *testing.T) {
	ctx := context.Background()
	c := mock.New()

	c.SeedFile("/Freebox/a/b/file.txt", []byte("keep-me"), "text/plain")

	// Copying descendant onto ancestor must fail without panicking or deleting source.
	copyTask, err := c.CopyFiles(ctx, []string{"/Freebox/a/b"}, "/Freebox/a", types.FileCopyModeOverwrite)
	if err != nil || copyTask.State != types.FileTaskStateFailed || copyTask.Error != types.FileTaskErrorCopyIntoItself {
		t.Fatalf("expected CopyFiles onto ancestor to fail with CopyIntoItself, got %+v, %v", copyTask, err)
	}
	if _, err := c.GetFileInfo(ctx, "/Freebox/a/b/file.txt"); err != nil {
		t.Fatalf("source descendant should remain intact after failed copy: %v", err)
	}

	// Moving descendant onto ancestor must also fail without panicking or deleting source.
	moveTask, err := c.MoveFiles(ctx, []string{"/Freebox/a/b"}, "/Freebox/a", types.FileMoveModeOverwrite)
	if err != nil || moveTask.State != types.FileTaskStateFailed || moveTask.Error != types.FileTaskErrorCopyIntoItself {
		t.Fatalf("expected MoveFiles onto ancestor to fail with CopyIntoItself, got %+v, %v", moveTask, err)
	}
	if _, err := c.GetFileInfo(ctx, "/Freebox/a/b/file.txt"); err != nil {
		t.Fatalf("source descendant should remain intact after failed move: %v", err)
	}

	// Copying ancestor into descendant or onto root must also fail cleanly.
	intoChild, err := c.CopyFiles(ctx, []string{"/Freebox/a"}, "/Freebox/a/b/sub", types.FileCopyModeOverwrite)
	if err != nil || intoChild.State != types.FileTaskStateFailed || intoChild.Error != types.FileTaskErrorCopyIntoItself {
		t.Fatalf("expected CopyFiles into descendant to fail with CopyIntoItself, got %+v, %v", intoChild, err)
	}
	ontoRoot, err := c.MoveFiles(ctx, []string{"/Freebox/a"}, "/", types.FileMoveModeOverwrite)
	if err != nil || ontoRoot.State != types.FileTaskStateFailed || ontoRoot.Error != types.FileTaskErrorCopyIntoItself {
		t.Fatalf("expected MoveFiles onto root to fail with CopyIntoItself, got %+v, %v", ontoRoot, err)
	}
	if _, err := c.GetFileInfo(ctx, "/Freebox/a/b/file.txt"); err != nil {
		t.Fatalf("source tree should remain intact: %v", err)
	}

	// Copying or moving a file under its own path must fail without mutating the file or creating a child.
	c.SeedFile("/Freebox/a.txt", []byte("plain-file"), "text/plain")
	copyUnderFile, err := c.CopyFiles(ctx, []string{"/Freebox/a.txt"}, "/Freebox/a.txt/child", types.FileCopyModeOverwrite)
	if err != nil || copyUnderFile.State != types.FileTaskStateFailed || copyUnderFile.Error != types.FileTaskErrorCopyIntoItself {
		t.Fatalf("expected CopyFiles under file path to fail with CopyIntoItself, got %+v, %v", copyUnderFile, err)
	}
	moveUnderFile, err := c.MoveFiles(ctx, []string{"/Freebox/a.txt"}, "/Freebox/a.txt/child", types.FileMoveModeOverwrite)
	if err != nil || moveUnderFile.State != types.FileTaskStateFailed || moveUnderFile.Error != types.FileTaskErrorCopyIntoItself {
		t.Fatalf("expected MoveFiles under file path to fail with CopyIntoItself, got %+v, %v", moveUnderFile, err)
	}
	if info, err := c.GetFileInfo(ctx, "/Freebox/a.txt"); err != nil || info.Type != types.FileTypeFile {
		t.Fatalf("expected source file /Freebox/a.txt to survive as a file, got %+v, %v", info, err)
	}
	if _, err := c.GetFileInfo(ctx, "/Freebox/a.txt/child"); !errors.Is(err, client.ErrPathNotFound) {
		t.Fatalf("expected no child created under /Freebox/a.txt, got %v", err)
	}
}

func TestUploadCancelAndSinglePublishSemantics(t *testing.T) {
	ctx := context.Background()
	c := mock.New()

	// 1. Writing after CancelUploadTask must fail and must not publish the file or flip status to done.
	writer, cancelID, err := c.FileUploadStart(ctx, types.FileUploadStartActionInput{
		Size:     10,
		Dirname:  types.Base64Path("/Freebox/Uploads"),
		Filename: "canceled.txt",
		Force:    types.FileUploadStartActionForceOverwrite,
	})
	if err != nil {
		t.Fatalf("FileUploadStart cancel test: %v", err)
	}
	if err := c.CancelUploadTask(ctx, cancelID); err != nil {
		t.Fatalf("CancelUploadTask: %v", err)
	}
	if _, err := writer.Write([]byte("0123456789")); err == nil {
		t.Fatal("expected Write after CancelUploadTask to return an error")
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("Close after cancel: %v", err)
	}
	task, err := c.GetUploadTask(ctx, cancelID)
	if err != nil || task.Status != types.UploadTaskStatusCancelled {
		t.Fatalf("expected task to remain canceled, got %+v, %v", task, err)
	}
	if _, err := c.GetFileInfo(ctx, "/Freebox/Uploads/canceled.txt"); !errors.Is(err, client.ErrPathNotFound) {
		t.Fatalf("expected canceled upload not to publish file, got %v", err)
	}

	// 2. Completion is a one-time transition: extra writes fail and Close does not republish a deleted file.
	payload := []byte("done-once!")
	w2, doneID, err := c.FileUploadStart(ctx, types.FileUploadStartActionInput{
		Size:     len(payload),
		Dirname:  types.Base64Path("/Freebox/Uploads"),
		Filename: "once.txt",
		Force:    types.FileUploadStartActionForceOverwrite,
	})
	if err != nil {
		t.Fatalf("FileUploadStart done-once test: %v", err)
	}
	if _, err := w2.Write(payload); err != nil {
		t.Fatalf("Write full payload: %v", err)
	}
	if _, err := w2.Write([]byte("extra")); err == nil {
		t.Fatal("expected Write after completion to return an error")
	}
	doneTask, err := c.GetUploadTask(ctx, doneID)
	if err != nil || doneTask.Status != types.UploadTaskStatusDone {
		t.Fatalf("expected UploadTaskStatusDone, got %+v, %v", doneTask, err)
	}
	if _, err := c.RemoveFiles(ctx, []string{"/Freebox/Uploads/once.txt"}); err != nil {
		t.Fatalf("RemoveFiles after publish: %v", err)
	}
	if err := w2.Close(); err != nil {
		t.Fatalf("Close after completion: %v", err)
	}
	if _, err := c.GetFileInfo(ctx, "/Freebox/Uploads/once.txt"); !errors.Is(err, client.ErrPathNotFound) {
		t.Fatalf("expected Close not to recreate deleted file, got %v", err)
	}
}
