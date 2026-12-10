package mock

import (
	"context"
	"crypto/md5"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"errors"
	"hash"
	"net/url"
	goPath "path"
	"sort"
	"strings"
	"time"

	"github.com/nikolalohinski/free-go/client"
	"github.com/nikolalohinski/free-go/types"
)

type downloadEntry struct {
	task     types.DownloadTask
	fileKeys []string
}

func cloneDownloadConfig(cfg types.DownloadConfiguration) types.DownloadConfiguration {
	out := cfg
	if cfg.Throttling.Schedule != nil {
		out.Throttling.Schedule = make([]types.DlThrottlingMode, len(cfg.Throttling.Schedule))
		copy(out.Throttling.Schedule, cfg.Throttling.Schedule)
	}
	return out
}

// GetDownloadConfiguration returns the current download configuration.
func (c *Client) GetDownloadConfiguration(ctx context.Context) (types.DownloadConfiguration, error) {
	if err := c.checkError(ctx, "GetDownloadConfiguration"); err != nil {
		return types.DownloadConfiguration{}, err
	}

	c.mu.RLock()
	defer c.mu.RUnlock()

	return cloneDownloadConfig(c.downloadConfig), nil
}

// UpdateDownloadConfiguration replaces the stored download configuration and
// returns the updated value.
func (c *Client) UpdateDownloadConfiguration(ctx context.Context, payload types.DownloadConfiguration) (types.DownloadConfiguration, error) {
	if err := c.checkError(ctx, "UpdateDownloadConfiguration"); err != nil {
		return types.DownloadConfiguration{}, err
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	c.downloadConfig = cloneDownloadConfig(payload)
	return cloneDownloadConfig(c.downloadConfig), nil
}

// ListDownloadTasks returns all download tasks sorted by ID.
func (c *Client) ListDownloadTasks(ctx context.Context) ([]types.DownloadTask, error) {
	if err := c.checkError(ctx, "ListDownloadTasks"); err != nil {
		return nil, err
	}

	c.mu.RLock()
	defer c.mu.RUnlock()

	ids := make([]int64, 0, len(c.downloadTasks))
	for id := range c.downloadTasks {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })

	result := make([]types.DownloadTask, 0, len(ids))
	for _, id := range ids {
		result = append(result, c.downloadTasks[id].task)
	}

	return result, nil
}

// GetDownloadTask returns the download task for identifier, or
// client.ErrTaskNotFound if it does not exist.
func (c *Client) GetDownloadTask(ctx context.Context, identifier int64) (types.DownloadTask, error) {
	if err := c.checkError(ctx, "GetDownloadTask"); err != nil {
		return types.DownloadTask{}, err
	}

	c.mu.RLock()
	defer c.mu.RUnlock()

	entry, ok := c.downloadTasks[identifier]
	if !ok {
		return types.DownloadTask{}, client.ErrTaskNotFound
	}

	return entry.task, nil
}

// AddDownloadTask validates request, resolves URL content from seeded data
// (or deterministic fallback bytes), verifies optional checksums, writes the
// resulting file(s) into the in-memory filesystem, and records a DownloadTask.
func (c *Client) AddDownloadTask(ctx context.Context, request types.DownloadRequest) (int64, error) {
	if err := c.checkError(ctx, "AddDownloadTask"); err != nil {
		return 0, err
	}

	if request.Filename != "" {
		if len(request.DownloadURLs) > 1 {
			return 0, errors.New("can not set filename with more than one download URL")
		}
		if request.Recursive {
			return 0, errors.New("can not set filename with a recursive download")
		}
	}

	if request.Hash != "" {
		if len(request.DownloadURLs) > 1 {
			return 0, errors.New("can not set hash with more than one download URL")
		}
		if request.Recursive {
			return 0, errors.New("can not set hash with a recursive download")
		}
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	downloadDir := request.DownloadDirectory
	if downloadDir == "" {
		downloadDir = string(c.downloadConfig.DownloadDir)
	}

	now := time.Now().UTC()
	c.nextDownloadID++
	taskID := c.nextDownloadID

	if len(request.DownloadURLs) == 0 {
		c.downloadTasks[taskID] = &downloadEntry{
			task: types.DownloadTask{
				ID:                taskID,
				Type:              types.DownloadTaskTypeHTTP,
				Name:              request.Filename,
				Status:            types.DownloadTaskStatusError,
				IOPriority:        types.DownloadTaskIOPriorityNormal,
				Error:             types.DownloadTaskErrorInvalidURL,
				CreatedTimestamp:  types.Timestamp{Time: now},
				DownloadDirectory: types.Base64Path(downloadDir),
			},
		}
		return taskID, nil
	}

	var totalSize int64
	var fileKeys []string
	taskName := request.Filename

	for _, rawURL := range request.DownloadURLs {
		content, ok := c.downloadURLData[rawURL]
		if !ok {
			content = []byte("mock-download-content:" + rawURL)
		}
		urlHashes := c.downloadURLHashes[rawURL]

		filename := request.Filename
		if filename == "" {
			filename = filenameFromURL(rawURL)
		}
		if taskName == "" {
			taskName = filename
		}

		if request.Hash != "" && !verifyDownloadHash(request.Hash, content, urlHashes) {
			c.downloadTasks[taskID] = &downloadEntry{
				task: types.DownloadTask{
					ID:                taskID,
					Type:              types.DownloadTaskTypeHTTP,
					Name:              taskName,
					Status:            types.DownloadTaskStatusError,
					IOPriority:        types.DownloadTaskIOPriorityNormal,
					SizeBytes:         int64(len(content)),
					Error:             types.DownloadTaskErrorBadHash,
					CreatedTimestamp:  types.Timestamp{Time: now},
					DownloadDirectory: types.Base64Path(downloadDir),
				},
			}
			return taskID, nil
		}

		fileKey := joinFSKey(downloadDir, filename)
		if err := c.writeFileLocked(fileKey, content, detectContentType(filename)); err != nil {
			return 0, err
		}
		if len(urlHashes) > 0 {
			c.fsEntries[fileKey].hashes = cloneHashes(urlHashes)
		}
		fileKeys = append(fileKeys, fileKey)
		totalSize += int64(len(content))
	}

	c.downloadTasks[taskID] = &downloadEntry{
		task: types.DownloadTask{
			ID:                 taskID,
			Type:               types.DownloadTaskTypeHTTP,
			Name:               taskName,
			Status:             types.DownloadTaskStatusDone,
			IOPriority:         types.DownloadTaskIOPriorityNormal,
			SizeBytes:          totalSize,
			ReceivedBytes:      totalSize,
			ReceivedPercentage: 10000,
			Error:              types.DownloadTaskErrorNone,
			CreatedTimestamp:   types.Timestamp{Time: now},
			DownloadDirectory:  types.Base64Path(downloadDir),
			ArchivePassword:    request.ArchivePassword,
		},
		fileKeys: fileKeys,
	}

	return taskID, nil
}

// UpdateDownloadTask updates status and/or IO priority of a download task, or
// returns client.ErrTaskNotFound if it does not exist.
func (c *Client) UpdateDownloadTask(ctx context.Context, identifier int64, payload types.DownloadTaskUpdate) error {
	if err := c.checkError(ctx, "UpdateDownloadTask"); err != nil {
		return err
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	entry, ok := c.downloadTasks[identifier]
	if !ok {
		return client.ErrTaskNotFound
	}

	if payload.Status != "" {
		entry.task.Status = payload.Status
	}
	if payload.IOPriority != "" {
		entry.task.IOPriority = payload.IOPriority
	}

	return nil
}

// DeleteDownloadTask removes the download task record while keeping downloaded
// files on disk. Returns client.ErrTaskNotFound if the task does not exist.
func (c *Client) DeleteDownloadTask(ctx context.Context, identifier int64) error {
	if err := c.checkError(ctx, "DeleteDownloadTask"); err != nil {
		return err
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	if _, ok := c.downloadTasks[identifier]; !ok {
		return client.ErrTaskNotFound
	}

	delete(c.downloadTasks, identifier)
	return nil
}

// EraseDownloadTask removes both the download task record and any files it
// wrote to the in-memory filesystem. Returns client.ErrTaskNotFound if the task
// does not exist.
func (c *Client) EraseDownloadTask(ctx context.Context, identifier int64) error {
	if err := c.checkError(ctx, "EraseDownloadTask"); err != nil {
		return err
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	entry, ok := c.downloadTasks[identifier]
	if !ok {
		return client.ErrTaskNotFound
	}

	for _, key := range entry.fileKeys {
		c.removePathLocked(key)
	}
	delete(c.downloadTasks, identifier)

	return nil
}

func filenameFromURL(rawURL string) string {
	parsed, err := url.Parse(rawURL)
	if err == nil && parsed.Path != "" {
		base := goPath.Base(parsed.Path)
		if base != "" && base != "/" && base != "." {
			return base
		}
	}
	return "download"
}

func verifyDownloadHash(spec string, content []byte, overrides map[types.HashType]string) bool {
	parts := strings.SplitN(spec, ":", 2)
	if len(parts) != 2 {
		return false
	}

	algo := strings.ToLower(strings.TrimSpace(parts[0]))
	expected := strings.ToLower(strings.TrimSpace(parts[1]))

	var (
		hashType types.HashType
		h        hash.Hash
	)
	switch algo {
	case "md5":
		hashType = types.HashTypeMD5
		h = md5.New()
	case "sha1":
		hashType = types.HashTypeSHA1
		h = sha1.New()
	case "sha256":
		hashType = types.HashTypeSHA256
		h = sha256.New()
	case "sha512":
		hashType = types.HashTypeSHA512
		h = sha512.New()
	default:
		return false
	}

	if override, ok := overrides[hashType]; ok && override != "" {
		return override == expected
	}

	_, _ = h.Write(content)
	actual := hex.EncodeToString(h.Sum(nil))
	return actual == expected
}
