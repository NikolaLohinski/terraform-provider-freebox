package mock

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"sort"
	"time"

	"github.com/nikolalohinski/free-go/client"
	"github.com/nikolalohinski/free-go/types"
)

type uploadEntry struct {
	task      types.UploadTask
	targetKey string
}

type uploadWriter struct {
	c         *Client
	taskID    int64
	targetKey string
	filename  string
	buf       bytes.Buffer
	closed    bool
}

func (w *uploadWriter) Write(p []byte) (int, error) {
	w.c.mu.Lock()
	defer w.c.mu.Unlock()

	if w.closed {
		return 0, io.ErrClosedPipe
	}

	entry, ok := w.c.uploadTasks[w.taskID]
	if !ok {
		return 0, client.ErrTaskNotFound
	}

	if entry.task.Status == types.UploadTaskStatusCancelled {
		return 0, errors.New("upload cancelled")
	}
	if entry.task.Status != types.UploadTaskStatusInProgress {
		return 0, fmt.Errorf("upload task %d is %s", w.taskID, entry.task.Status)
	}

	// Mirror free-go/client/file_upload.go: ChunkWriter.Write computes
	// written := responseData.TotalLen - w.written and returns io.ErrShortWrite
	// when written != len(data), without advancing w.written past what the
	// server accepted; Close() then takes the default branch
	// (w.written != w.expected) and sends upload_cancel so nothing is published.
	//
	// Real-client caveat (documented only, NOT emulated here): in real free-go,
	// if a caller ignores the io.ErrShortWrite and w.written has already
	// reached w.expected, Close() takes the finalize branch and would publish a
	// truncated file. The mock fails the task and never publishes after an
	// oversized write.
	if entry.task.Uploaded+int64(len(p)) > entry.task.Size {
		entry.task.Status = types.UploadTaskStatusFailed
		entry.task.LastUpdate = types.Timestamp{Time: time.Now().UTC()}
		return 0, fmt.Errorf("upload task %d exceeds declared size %d: %w", w.taskID, entry.task.Size, io.ErrShortWrite)
	}

	n, err := w.buf.Write(p)
	entry.task.Uploaded += int64(n)
	entry.task.LastUpdate = types.Timestamp{Time: time.Now().UTC()}

	return n, err
}

func (w *uploadWriter) Close() error {
	w.c.mu.Lock()
	defer w.c.mu.Unlock()

	if w.closed {
		return nil
	}
	w.closed = true

	entry, ok := w.c.uploadTasks[w.taskID]
	if !ok {
		return nil
	}

	if entry.task.Status != types.UploadTaskStatusInProgress {
		return nil
	}

	entry.task.LastUpdate = types.Timestamp{Time: time.Now().UTC()}

	if entry.task.Uploaded != entry.task.Size {
		entry.task.Status = types.UploadTaskStatusCancelled
		return nil
	}

	if err := w.c.writeFileLocked(w.targetKey, w.buf.Bytes(), detectContentType(w.filename)); err != nil {
		entry.task.Status = types.UploadTaskStatusFailed
		return err
	}

	entry.task.Status = types.UploadTaskStatusDone
	return nil
}

// FileUploadStart initiates an in-memory file upload and returns a writer and
// upload task ID. Mirroring free-go/client/file_upload.go (WebSocket
// start-confirmation handling via FileUploadStartResponse.GetError), conflicts
// surface as a wrapped *types.WebSocketResponseError rather than HTTP
// *client.APIError or client.ErrDestinationConflict.
func (c *Client) FileUploadStart(ctx context.Context, input types.FileUploadStartActionInput) (io.WriteCloser, int64, error) {
	if err := c.checkError(ctx, "FileUploadStart"); err != nil {
		return nil, 0, err
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	if input.Size < 0 {
		return nil, 0, fmt.Errorf("invalid upload size %d", input.Size)
	}

	targetKey := joinFSKey(string(input.Dirname), input.Filename)
	if err := c.validateParentDirsLocked(targetKey); err != nil {
		return nil, 0, fmt.Errorf("start confirmation: %w", &types.WebSocketResponseError{
			ErrorCode: destinationConflictCode,
			Message:   "destination ancestor is not a directory",
		})
	}
	if input.Force == types.FileUploadStartActionForceMissing {
		if _, exists := c.fsEntries[targetKey]; exists {
			return nil, 0, fmt.Errorf("start confirmation: %w", &types.WebSocketResponseError{
				ErrorCode: destinationConflictCode,
				Message:   "file or folder already exists",
			})
		}
	}

	now := time.Now().UTC()
	c.nextUploadID++
	taskID := c.nextUploadID

	task := types.UploadTask{
		ID:         taskID,
		Size:       int64(input.Size),
		Uploaded:   0,
		Status:     types.UploadTaskStatusInProgress,
		StartDate:  types.Timestamp{Time: now},
		LastUpdate: types.Timestamp{Time: now},
		UploadName: input.Filename,
		Dirname:    string(input.Dirname),
	}

	c.uploadTasks[taskID] = &uploadEntry{
		task:      task,
		targetKey: targetKey,
	}

	writer := &uploadWriter{
		c:         c,
		taskID:    taskID,
		targetKey: targetKey,
		filename:  input.Filename,
	}

	return writer, taskID, nil
}

// GetUploadTask returns the upload task for identifier, or
// client.ErrTaskNotFound if it does not exist.
func (c *Client) GetUploadTask(ctx context.Context, identifier int64) (types.UploadTask, error) {
	if err := c.checkError(ctx, "GetUploadTask"); err != nil {
		return types.UploadTask{}, err
	}

	c.mu.RLock()
	defer c.mu.RUnlock()

	entry, ok := c.uploadTasks[identifier]
	if !ok {
		return types.UploadTask{}, client.ErrTaskNotFound
	}

	return entry.task, nil
}

// ListUploadTasks returns all upload tasks sorted by ID.
func (c *Client) ListUploadTasks(ctx context.Context) ([]types.UploadTask, error) {
	if err := c.checkError(ctx, "ListUploadTasks"); err != nil {
		return nil, err
	}

	c.mu.RLock()
	defer c.mu.RUnlock()

	ids := make([]int64, 0, len(c.uploadTasks))
	for id := range c.uploadTasks {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })

	result := make([]types.UploadTask, 0, len(ids))
	for _, id := range ids {
		result = append(result, c.uploadTasks[id].task)
	}

	return result, nil
}

// CancelUploadTask marks an in-progress upload task as canceled. Calling it on
// an already-completed task succeeds without error, matching Freebox cleanup
// semantics. Returns client.ErrTaskNotFound if the task does not exist.
func (c *Client) CancelUploadTask(ctx context.Context, identifier int64) error {
	if err := c.checkError(ctx, "CancelUploadTask"); err != nil {
		return err
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	entry, ok := c.uploadTasks[identifier]
	if !ok {
		return client.ErrTaskNotFound
	}

	if entry.task.Status != types.UploadTaskStatusDone {
		entry.task.Status = types.UploadTaskStatusCancelled
	}
	entry.task.LastUpdate = types.Timestamp{Time: time.Now().UTC()}

	return nil
}

// DeleteUploadTask deletes an upload task, or returns client.ErrTaskNotFound if
// it does not exist.
func (c *Client) DeleteUploadTask(ctx context.Context, identifier int64) error {
	if err := c.checkError(ctx, "DeleteUploadTask"); err != nil {
		return err
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	if _, ok := c.uploadTasks[identifier]; !ok {
		return client.ErrTaskNotFound
	}

	delete(c.uploadTasks, identifier)
	return nil
}

// CleanUploadTasks removes all upload tasks that are no longer in progress.
func (c *Client) CleanUploadTasks(ctx context.Context) error {
	if err := c.checkError(ctx, "CleanUploadTasks"); err != nil {
		return err
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	for id, entry := range c.uploadTasks {
		if entry.task.Status != types.UploadTaskStatusInProgress {
			delete(c.uploadTasks, id)
		}
	}

	return nil
}
