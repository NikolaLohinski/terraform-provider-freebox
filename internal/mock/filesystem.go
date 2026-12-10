package mock

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"fmt"
	"hash"
	"mime"
	goPath "path"
	"sort"
	"strings"
	"time"

	"github.com/nikolalohinski/free-go/client"
	"github.com/nikolalohinski/free-go/types"
)

const destinationConflictCode = "destination_conflict"

func isSameOrDescendant(child, ancestor string) bool {
	return child == ancestor || (ancestor != "" && strings.HasPrefix(child, ancestor+"/"))
}

type fsEntry struct {
	isDir       bool
	content     []byte
	contentType string
	modTime     uint64
	hidden      bool
	hashes      map[types.HashType]string
}

// normalizeFSKey converts any Freebox path (with or without leading/trailing
// slash) into a canonical lookup key without a leading slash. Root "/" maps to
// "".
func normalizeFSKey(p string) string {
	cleaned := goPath.Clean("/" + strings.TrimSpace(p))
	return strings.TrimPrefix(cleaned, "/")
}

func joinFSKey(parent, name string) string {
	p := normalizeFSKey(parent)
	n := strings.Trim(name, "/")
	if p == "" {
		return normalizeFSKey(n)
	}
	if n == "" {
		return p
	}
	return normalizeFSKey(p + "/" + n)
}

func splitFSKey(key string) (parentKey, name string) {
	if key == "" {
		return "", ""
	}
	idx := strings.LastIndex(key, "/")
	if idx < 0 {
		return "", key
	}
	return key[:idx], key[idx+1:]
}

func buildFileInfoForRequest(reqPath string, entry *fsEntry) types.FileInfo {
	clean := goPath.Clean(reqPath)
	parent := goPath.Dir(clean)
	name := goPath.Base(clean)

	if clean == "/" {
		parent = "/"
		name = ""
	} else if parent == "." {
		parent = ""
	}

	info := types.FileInfo{
		Parent:       types.Base64Path(parent),
		Modification: entry.modTime,
		Hidden:       entry.hidden || strings.HasPrefix(name, "."),
		Name:         name,
		Path:         types.Base64Path(clean),
	}

	if entry.isDir {
		info.Type = types.FileTypeDirectory
		info.MimeType = "inode/directory"
	} else {
		info.Type = types.FileTypeFile
		info.SizeBytes = uint64(len(entry.content))
		info.MimeType = entry.contentType
		if info.MimeType == "" {
			info.MimeType = detectContentType(name)
		}
	}

	return info
}

func detectContentType(name string) string {
	if ext := goPath.Ext(name); ext != "" {
		if detected := mime.TypeByExtension(ext); detected != "" {
			return detected
		}
	}
	return "application/octet-stream"
}

func (c *Client) validateParentDirsLocked(key string) error {
	parentKey, _ := splitFSKey(key)
	if parentKey == "" {
		return nil
	}

	parts := strings.Split(parentKey, "/")
	curr := ""
	for _, part := range parts {
		if curr == "" {
			curr = part
		} else {
			curr += "/" + part
		}
		if entry, ok := c.fsEntries[curr]; ok && !entry.isDir {
			return client.ErrDestinationConflict
		}
	}
	return nil
}

func (c *Client) ensureParentDirsLocked(key string) error {
	if err := c.validateParentDirsLocked(key); err != nil {
		return err
	}

	parentKey, _ := splitFSKey(key)
	if parentKey == "" {
		return nil
	}

	now := uint64(time.Now().Unix())
	parts := strings.Split(parentKey, "/")
	curr := ""
	for _, part := range parts {
		if curr == "" {
			curr = part
		} else {
			curr += "/" + part
		}
		if _, ok := c.fsEntries[curr]; !ok {
			c.fsEntries[curr] = &fsEntry{
				isDir:   true,
				modTime: now,
			}
		}
	}
	return nil
}

func (c *Client) writeFileLocked(key string, content []byte, contentType string) error {
	if err := c.ensureParentDirsLocked(key); err != nil {
		return err
	}
	buf := make([]byte, len(content))
	copy(buf, content)
	if contentType == "" {
		_, name := splitFSKey(key)
		contentType = detectContentType(name)
	}
	delete(c.virtualDisks, key)
	c.fsEntries[key] = &fsEntry{
		isDir:       false,
		content:     buf,
		contentType: contentType,
		modTime:     uint64(time.Now().Unix()),
	}
	return nil
}

func (c *Client) removePathLocked(key string) {
	delete(c.fsEntries, key)
	delete(c.virtualDisks, key)
	prefix := key + "/"
	for k := range c.fsEntries {
		if strings.HasPrefix(k, prefix) {
			delete(c.fsEntries, k)
			delete(c.virtualDisks, k)
		}
	}
}

func (c *Client) nextUniqueKeyLocked(dstKey string, reserved map[string]struct{}) string {
	isTaken := func(k string) bool {
		if _, exists := c.fsEntries[k]; exists {
			return true
		}
		if _, isReserved := reserved[k]; isReserved {
			return true
		}
		return false
	}
	ext := goPath.Ext(dstKey)
	base := strings.TrimSuffix(dstKey, ext)
	candidate := base + "_copy" + ext
	if !isTaken(candidate) {
		return candidate
	}
	for i := 2; ; i++ {
		candidate = fmt.Sprintf("%s_copy_%d%s", base, i, ext)
		if !isTaken(candidate) {
			return candidate
		}
	}
}

func cloneFSTask(t types.FileSystemTask) types.FileSystemTask {
	out := t
	if t.Sources != nil {
		out.Sources = make([]string, len(t.Sources))
		copy(out.Sources, t.Sources)
	}
	return out
}

// GetFileInfo returns metadata for the file or directory at path, or
// client.ErrPathNotFound if it does not exist.
func (c *Client) GetFileInfo(ctx context.Context, p string) (types.FileInfo, error) {
	if err := c.checkError(ctx, "GetFileInfo"); err != nil {
		return types.FileInfo{}, err
	}

	c.mu.RLock()
	defer c.mu.RUnlock()

	key := normalizeFSKey(p)
	entry, ok := c.fsEntries[key]
	if !ok {
		return types.FileInfo{}, client.ErrPathNotFound
	}

	return buildFileInfoForRequest(p, entry), nil
}

// GetFile returns a reader over a copy of the file bytes at path, or
// client.ErrPathNotFound if it does not exist or is a directory.
func (c *Client) GetFile(ctx context.Context, p string) (types.File, error) {
	if err := c.checkError(ctx, "GetFile"); err != nil {
		return types.File{}, err
	}

	c.mu.RLock()
	defer c.mu.RUnlock()

	key := normalizeFSKey(p)
	entry, ok := c.fsEntries[key]
	if !ok || entry.isDir {
		return types.File{}, client.ErrPathNotFound
	}

	buf := make([]byte, len(entry.content))
	copy(buf, entry.content)

	_, name := splitFSKey(key)
	ct := entry.contentType
	if ct == "" {
		ct = detectContentType(name)
	}

	return types.File{
		ContentType: ct,
		FileName:    name,
		Content:     bytes.NewReader(buf),
	}, nil
}

// ListFiles returns sorted FileInfo entries for the direct children of dirPath,
// excluding dirPath itself. Returns client.ErrPathNotFound if dirPath does not
// exist or is not a directory.
func (c *Client) ListFiles(ctx context.Context, dirPath string) ([]types.FileInfo, error) {
	if err := c.checkError(ctx, "ListFiles"); err != nil {
		return nil, err
	}

	c.mu.RLock()
	defer c.mu.RUnlock()

	dirKey := normalizeFSKey(dirPath)
	entry, ok := c.fsEntries[dirKey]
	if !ok || !entry.isDir {
		return nil, client.ErrPathNotFound
	}

	cleanDir := goPath.Clean(dirPath)
	var childKeys []string
	for k := range c.fsEntries {
		if k == "" || k == dirKey {
			continue
		}
		parentKey, _ := splitFSKey(k)
		if parentKey == dirKey {
			childKeys = append(childKeys, k)
		}
	}

	sort.Strings(childKeys)

	files := make([]types.FileInfo, 0, len(childKeys))
	for _, ck := range childKeys {
		_, childName := splitFSKey(ck)
		childReqPath := goPath.Join(cleanDir, childName)
		files = append(files, buildFileInfoForRequest(childReqPath, c.fsEntries[ck]))
	}

	return files, nil
}

// CreateDirectory creates a directory named name under parent. Mirroring
// free-go/client/filesystem.go, returns client.ErrDestinationConflict if the
// target path already exists or any ancestor (including parent) is a regular
// file, or client.ErrPathNotFound if a non-root parent does not exist.
func (c *Client) CreateDirectory(ctx context.Context, parent, name string) (string, error) {
	if err := c.checkError(ctx, "CreateDirectory"); err != nil {
		return "", err
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	targetKey := joinFSKey(parent, name)
	if err := c.validateParentDirsLocked(targetKey); err != nil {
		return "", client.ErrDestinationConflict
	}

	parentKey := normalizeFSKey(parent)
	if parentKey != "" {
		if _, ok := c.fsEntries[parentKey]; !ok {
			return "", client.ErrPathNotFound
		}
	}

	if _, exists := c.fsEntries[targetKey]; exists {
		return "", client.ErrDestinationConflict
	}

	c.fsEntries[targetKey] = &fsEntry{
		isDir:   true,
		modTime: uint64(time.Now().Unix()),
	}

	return goPath.Join(parent, name), nil
}

// RemoveFiles removes all specified files and directory subtrees and records a
// completed FileSystemTask.
func (c *Client) RemoveFiles(ctx context.Context, paths []string) (types.FileSystemTask, error) {
	if err := c.checkError(ctx, "RemoveFiles"); err != nil {
		return types.FileSystemTask{}, err
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	now := time.Now().Unix()
	c.nextFSTaskID++
	task := types.FileSystemTask{
		ID:               c.nextFSTaskID,
		Type:             types.FileTaskTypeRemove,
		State:            types.FileTaskStateDone,
		Error:            types.FileTaskErrorNone,
		NumberFiles:      int64(len(paths)),
		CreatedTimestamp: now,
		StartedTimestamp: now,
		DoneTimestamp:    now,
		ProgressPercent:  100,
		Sources:          append([]string(nil), paths...),
	}

	for _, p := range paths {
		key := normalizeFSKey(p)
		if _, ok := c.fsEntries[key]; !ok {
			task.State = types.FileTaskStateFailed
			task.Error = types.FileTaskErrorFileNotFound
			task.ProgressPercent = 0
			c.fsTasks[task.ID] = task
			return cloneFSTask(task), nil
		}
	}

	for _, p := range paths {
		key := normalizeFSKey(p)
		c.removePathLocked(key)
		task.NumberFilesDone++
	}

	c.fsTasks[task.ID] = task
	return cloneFSTask(task), nil
}

func destinationConflictErr(move bool, msg string) error {
	if move {
		return client.ErrDestinationConflict
	}
	return fmt.Errorf("failed to POST to fs/cp/ endpoint: %w", &client.APIError{
		Code:    destinationConflictCode,
		Message: msg,
	})
}

// MoveFiles moves files or directory subtrees from sources to destination,
// applying mode on conflicts and recording a FileSystemTask.
//
// Mirroring free-go/client/filesystem.go, destination-ancestor and batch
// overlap conflicts return client.ErrDestinationConflict synchronously without
// mutating any filesystem entries (preserving sources and destination intact).
// Note: whether a real Freebox OS device rejects these synchronously via HTTP
// destination_conflict or asynchronously via a failed FileSystemTask is
// UNVERIFIED against physical hardware.
func (c *Client) MoveFiles(ctx context.Context, sources []string, destination string, mode types.FileMoveMode) (types.FileSystemTask, error) {
	if err := c.checkError(ctx, "MoveFiles"); err != nil {
		return types.FileSystemTask{}, err
	}

	return c.transferFiles(sources, destination, string(mode), true)
}

// CopyFiles copies files or directory subtrees from sources to destination,
// applying mode on conflicts and recording a FileSystemTask.
//
// Mirroring free-go/client/filesystem.go, CopyFiles does not map
// destination_conflict to client.ErrDestinationConflict, so destination-ancestor
// and batch overlap conflicts surface as a wrapped *client.APIError with
// Code == "destination_conflict" synchronously without mutating any filesystem
// entries. Note: sync-vs-async rejection (HTTP destination_conflict vs an async
// FileSystemTask error) is UNVERIFIED against physical hardware.
func (c *Client) CopyFiles(ctx context.Context, sources []string, destination string, mode types.FileCopyMode) (types.FileSystemTask, error) {
	if err := c.checkError(ctx, "CopyFiles"); err != nil {
		return types.FileSystemTask{}, err
	}

	return c.transferFiles(sources, destination, string(mode), false)
}

func (c *Client) transferFiles(sources []string, destination, mode string, move bool) (types.FileSystemTask, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	now := time.Now().Unix()
	taskType := types.FileTaskTypeCopy
	if move {
		taskType = types.FileTaskTypeMove
	}

	recordFailedTask := func(setErr func(*types.FileSystemTask)) types.FileSystemTask {
		c.nextFSTaskID++
		task := types.FileSystemTask{
			ID:               c.nextFSTaskID,
			Type:             taskType,
			State:            types.FileTaskStateFailed,
			NumberFiles:      int64(len(sources)),
			CreatedTimestamp: now,
			StartedTimestamp: now,
			DoneTimestamp:    now,
			ProgressPercent:  0,
			Sources:          append([]string(nil), sources...),
			Destination:      destination,
		}
		setErr(&task)
		c.fsTasks[task.ID] = task
		return cloneFSTask(task)
	}

	rawDstKey := normalizeFSKey(destination)

	type plannedTransfer struct {
		srcKey string
		dstKey string
	}
	plans := make([]plannedTransfer, 0, len(sources))

	// Phase 1: validate all sources, destination ancestors, and pairwise batch
	// overlaps before mutating any state so a rejected copy or move never
	// creates partial directories, mutates the destination, or removes sources.
	for _, src := range sources {
		srcKey := normalizeFSKey(src)
		srcEntry, ok := c.fsEntries[srcKey]
		if !ok {
			return recordFailedTask(func(t *types.FileSystemTask) { t.Error = types.FileTaskErrorFileNotFound }), nil
		}

		dstKey := rawDstKey
		if len(sources) > 1 {
			_, base := splitFSKey(srcKey)
			dstKey = joinFSKey(rawDstKey, base)
		} else if dstEntry, exists := c.fsEntries[rawDstKey]; exists && dstEntry.isDir && !srcEntry.isDir {
			_, base := splitFSKey(srcKey)
			dstKey = joinFSKey(rawDstKey, base)
		}

		if err := c.validateParentDirsLocked(dstKey); err != nil {
			return types.FileSystemTask{}, destinationConflictErr(move, "destination ancestor is not a directory")
		}

		plans = append(plans, plannedTransfer{srcKey: srcKey, dstKey: dstKey})
	}

	// Reject any pairwise overlapping batch before applying mutations:
	// - one source equal to or inside another source's subtree
	// - any destination equal to or inside another source's subtree (or vice versa)
	// - nested destinations (always invalid)
	// - two sources resolving to the exact same destination path: allowed in
	//   FileCopyModeBoth / FileMoveModeBoth ("both"), where Phase 2 suffixes
	//   colliding entries so both survive under distinct names; rejected in
	//   overwrite/skip/recent/default modes before any state mutation (exact
	//   hardware behavior for intra-batch same-basename collisions in non-both
	//   modes is UNVERIFIED against a physical Freebox).
	allowSameDst := mode == string(types.FileCopyModeBoth)
	for i := 0; i < len(plans); i++ {
		for j := i + 1; j < len(plans); j++ {
			a, b := plans[i], plans[j]
			if isSameOrDescendant(a.srcKey, b.srcKey) || isSameOrDescendant(b.srcKey, a.srcKey) {
				return types.FileSystemTask{}, destinationConflictErr(move, "overlapping batch sources")
			}
			if isSameOrDescendant(a.dstKey, b.srcKey) || isSameOrDescendant(b.dstKey, a.srcKey) ||
				isSameOrDescendant(a.srcKey, b.dstKey) || isSameOrDescendant(b.srcKey, a.dstKey) {
				return types.FileSystemTask{}, destinationConflictErr(move, "batch destination overlaps source subtree")
			}
			if a.dstKey == b.dstKey {
				if !allowSameDst {
					return types.FileSystemTask{}, destinationConflictErr(move, "overlapping batch destinations")
				}
			} else if isSameOrDescendant(a.dstKey, b.dstKey) || isSameOrDescendant(b.dstKey, a.dstKey) {
				return types.FileSystemTask{}, destinationConflictErr(move, "overlapping batch destinations")
			}
		}
	}

	for _, plan := range plans {
		if plan.srcKey == plan.dstKey {
			return recordFailedTask(func(t *types.FileSystemTask) { t.Error = types.FileTaskErrorSameFile }), nil
		}
		if plan.srcKey == "" || plan.dstKey == "" ||
			strings.HasPrefix(plan.dstKey, plan.srcKey+"/") ||
			strings.HasPrefix(plan.srcKey, plan.dstKey+"/") {
			return recordFailedTask(func(t *types.FileSystemTask) { t.Error = types.FileTaskErrorCopyIntoItself }), nil
		}
	}

	// Phase 2: apply validated transfers.
	c.nextFSTaskID++
	task := types.FileSystemTask{
		ID:               c.nextFSTaskID,
		Type:             taskType,
		State:            types.FileTaskStateDone,
		Error:            types.FileTaskErrorNone,
		NumberFiles:      int64(len(sources)),
		CreatedTimestamp: now,
		StartedTimestamp: now,
		DoneTimestamp:    now,
		ProgressPercent:  100,
		Sources:          append([]string(nil), sources...),
		Destination:      destination,
	}

	reservedSources := make(map[string]struct{}, len(plans))
	for _, plan := range plans {
		reservedSources[plan.srcKey] = struct{}{}
	}

	for _, plan := range plans {
		srcEntry := c.fsEntries[plan.srcKey]
		dstKey := plan.dstKey

		if existing, exists := c.fsEntries[dstKey]; exists {
			switch mode {
			case string(types.FileCopyModeSkip):
				task.NumberFilesDone++
				continue
			case string(types.FileCopyModeRecent):
				if srcEntry.modTime <= existing.modTime {
					task.NumberFilesDone++
					continue
				}
				c.removePathLocked(dstKey)
			case string(types.FileCopyModeBoth):
				dstKey = c.nextUniqueKeyLocked(dstKey, reservedSources)
			default:
				// Overwrite mode (or empty default).
				c.removePathLocked(dstKey)
			}
		}

		if err := c.ensureParentDirsLocked(dstKey); err != nil {
			return types.FileSystemTask{}, destinationConflictErr(move, "destination ancestor is not a directory")
		}
		c.copySubtreeLocked(plan.srcKey, dstKey)
		if move {
			c.removePathLocked(plan.srcKey)
		}

		task.NumberFilesDone++
	}

	c.fsTasks[task.ID] = task
	return cloneFSTask(task), nil
}

func (c *Client) copySubtreeLocked(srcKey, dstKey string) {
	cloneEntry := func(e *fsEntry) *fsEntry {
		cp := &fsEntry{
			isDir:       e.isDir,
			contentType: e.contentType,
			modTime:     e.modTime,
			hidden:      e.hidden,
		}
		if e.content != nil {
			cp.content = make([]byte, len(e.content))
			copy(cp.content, e.content)
		}
		if e.hashes != nil {
			cp.hashes = cloneHashes(e.hashes)
		}
		return cp
	}

	srcEntry := c.fsEntries[srcKey]
	c.fsEntries[dstKey] = cloneEntry(srcEntry)
	if vd, ok := c.virtualDisks[srcKey]; ok {
		c.virtualDisks[dstKey] = vd
	}

	if !srcEntry.isDir {
		return
	}

	prefix := srcKey + "/"
	var childKeys []string
	for k := range c.fsEntries {
		if strings.HasPrefix(k, prefix) {
			childKeys = append(childKeys, k)
		}
	}

	for _, ck := range childKeys {
		rel := strings.TrimPrefix(ck, prefix)
		newKey := dstKey + "/" + rel
		c.fsEntries[newKey] = cloneEntry(c.fsEntries[ck])
		if vd, ok := c.virtualDisks[ck]; ok {
			c.virtualDisks[newKey] = vd
		}
	}
}

// AddHashFileTask computes the requested cryptographic digest (md5, sha1,
// sha256, sha512) of the file in memory and records a FileSystemTask whose
// digest can be fetched via GetHashResult. Missing files or unknown hash types
// produce a failed task rather than an immediate transport error.
func (c *Client) AddHashFileTask(ctx context.Context, payload types.HashPayload) (types.FileSystemTask, error) {
	if err := c.checkError(ctx, "AddHashFileTask"); err != nil {
		return types.FileSystemTask{}, err
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	now := time.Now().Unix()
	c.nextFSTaskID++
	task := types.FileSystemTask{
		ID:               c.nextFSTaskID,
		Type:             types.FileTaskTypeHash,
		State:            types.FileTaskStateDone,
		Error:            types.FileTaskErrorNone,
		CreatedTimestamp: now,
		StartedTimestamp: now,
		DoneTimestamp:    now,
		ProgressPercent:  100,
		Sources:          []string{string(payload.Path)},
	}

	key := normalizeFSKey(string(payload.Path))
	entry, ok := c.fsEntries[key]
	if !ok || entry.isDir {
		task.State = types.FileTaskStateFailed
		task.Error = types.FileTaskErrorFileNotFound
		task.ProgressPercent = 0
		c.fsTasks[task.ID] = task
		return cloneFSTask(task), nil
	}

	var h hash.Hash
	switch payload.HashType {
	case types.HashTypeMD5:
		h = md5.New()
	case types.HashTypeSHA1:
		h = sha1.New()
	case types.HashTypeSHA256:
		h = sha256.New()
	case types.HashTypeSHA512:
		h = sha512.New()
	default:
		task.State = types.FileTaskStateFailed
		task.Error = types.FileTaskErrorUnknownHashType
		task.ProgressPercent = 0
		c.fsTasks[task.ID] = task
		return cloneFSTask(task), nil
	}

	var digest string
	if override, ok := entry.hashes[payload.HashType]; ok && override != "" {
		digest = override
	} else {
		_, _ = h.Write(entry.content)
		digest = hex.EncodeToString(h.Sum(nil))
	}

	task.TotalBytes = int64(len(entry.content))
	task.TotalBytesDone = int64(len(entry.content))
	task.NumberFiles = 1
	task.NumberFilesDone = 1
	c.fsTasks[task.ID] = task
	c.hashResults[task.ID] = digest

	return cloneFSTask(task), nil
}

// GetHashResult returns the computed hex digest for a completed hash task, or
// client.ErrTaskNotFound if the task does not exist or has no hash result.
func (c *Client) GetHashResult(ctx context.Context, identifier int64) (string, error) {
	if err := c.checkError(ctx, "GetHashResult"); err != nil {
		return "", err
	}

	c.mu.RLock()
	defer c.mu.RUnlock()

	digest, ok := c.hashResults[identifier]
	if !ok {
		return "", client.ErrTaskNotFound
	}

	return digest, nil
}

// ExtractFile extracts an archive file from payload.Src into payload.Dst and
// records a FileSystemTask. Mirroring free-go/client/filesystem.go, ExtractFile
// does not map destination_conflict to client.ErrDestinationConflict, so
// non-directory destination/ancestor conflicts surface as a wrapped
// *client.APIError with Code == "destination_conflict" synchronously without
// mutating state. Note: sync-vs-async rejection (HTTP destination_conflict vs
// an async FileSystemTask error) is UNVERIFIED against physical hardware.
func (c *Client) ExtractFile(ctx context.Context, payload types.ExtractFilePayload) (types.FileSystemTask, error) {
	if err := c.checkError(ctx, "ExtractFile"); err != nil {
		return types.FileSystemTask{}, err
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	now := time.Now().Unix()

	srcKey := normalizeFSKey(string(payload.Src))
	srcEntry, ok := c.fsEntries[srcKey]
	if !ok || srcEntry.isDir {
		c.nextFSTaskID++
		task := types.FileSystemTask{
			ID:               c.nextFSTaskID,
			Type:             types.FileTaskTypeExtract,
			State:            types.FileTaskStateFailed,
			Error:            types.FileTaskErrorFileNotFound,
			CreatedTimestamp: now,
			StartedTimestamp: now,
			DoneTimestamp:    now,
			ProgressPercent:  0,
			Sources:          []string{string(payload.Src)},
			Destination:      string(payload.Dst),
		}
		c.fsTasks[task.ID] = task
		return cloneFSTask(task), nil
	}

	dstDirKey := normalizeFSKey(string(payload.Dst))
	if dstDirKey != "" {
		if existing, exists := c.fsEntries[dstDirKey]; exists && !existing.isDir {
			return types.FileSystemTask{}, fmt.Errorf("failed to POST to fs/extract/ endpoint: %w", &client.APIError{
				Code:    destinationConflictCode,
				Message: "destination is not a directory",
			})
		}
		if err := c.validateParentDirsLocked(dstDirKey); err != nil {
			return types.FileSystemTask{}, fmt.Errorf("failed to POST to fs/extract/ endpoint: %w", &client.APIError{
				Code:    destinationConflictCode,
				Message: "destination ancestor is not a directory",
			})
		}
	}

	_, base := splitFSKey(srcKey)
	ext := goPath.Ext(base)
	outName := strings.TrimSuffix(base, ext)
	if outName == "" {
		outName = base + ".extracted"
	}
	outKey := joinFSKey(dstDirKey, outName)

	c.nextFSTaskID++
	task := types.FileSystemTask{
		ID:               c.nextFSTaskID,
		Type:             types.FileTaskTypeExtract,
		State:            types.FileTaskStateDone,
		Error:            types.FileTaskErrorNone,
		CreatedTimestamp: now,
		StartedTimestamp: now,
		DoneTimestamp:    now,
		ProgressPercent:  100,
		Sources:          []string{string(payload.Src)},
		Destination:      string(payload.Dst),
	}

	if _, exists := c.fsEntries[outKey]; exists && !payload.Overwrite {
		task.State = types.FileTaskStateFailed
		task.Error = types.FileTaskErrorFileExists
		task.ProgressPercent = 0
		c.fsTasks[task.ID] = task
		return cloneFSTask(task), nil
	}

	if dstDirKey != "" {
		if err := c.ensureParentDirsLocked(dstDirKey); err != nil {
			return types.FileSystemTask{}, fmt.Errorf("failed to POST to fs/extract/ endpoint: %w", &client.APIError{
				Code:    destinationConflictCode,
				Message: "destination ancestor is not a directory",
			})
		}
		if _, exists := c.fsEntries[dstDirKey]; !exists {
			c.fsEntries[dstDirKey] = &fsEntry{
				isDir:   true,
				modTime: uint64(now),
			}
		}
	}

	if err := c.writeFileLocked(outKey, srcEntry.content, detectContentType(outName)); err != nil {
		return types.FileSystemTask{}, fmt.Errorf("failed to POST to fs/extract/ endpoint: %w", &client.APIError{
			Code:    destinationConflictCode,
			Message: "destination ancestor is not a directory",
		})
	}
	if payload.DeleteArchive {
		c.removePathLocked(srcKey)
	}

	task.NumberFiles = 1
	task.NumberFilesDone = 1
	task.TotalBytes = int64(len(srcEntry.content))
	task.TotalBytesDone = int64(len(srcEntry.content))
	c.fsTasks[task.ID] = task

	return cloneFSTask(task), nil
}

// ListFileSystemTasks returns all filesystem tasks sorted by ID.
func (c *Client) ListFileSystemTasks(ctx context.Context) ([]types.FileSystemTask, error) {
	if err := c.checkError(ctx, "ListFileSystemTasks"); err != nil {
		return nil, err
	}

	c.mu.RLock()
	defer c.mu.RUnlock()

	ids := make([]int64, 0, len(c.fsTasks))
	for id := range c.fsTasks {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })

	result := make([]types.FileSystemTask, 0, len(ids))
	for _, id := range ids {
		result = append(result, cloneFSTask(c.fsTasks[id]))
	}

	return result, nil
}

// GetFileSystemTask returns the filesystem task with the given ID, or
// client.ErrTaskNotFound if it does not exist.
func (c *Client) GetFileSystemTask(ctx context.Context, identifier int64) (types.FileSystemTask, error) {
	if err := c.checkError(ctx, "GetFileSystemTask"); err != nil {
		return types.FileSystemTask{}, err
	}

	c.mu.RLock()
	defer c.mu.RUnlock()

	task, ok := c.fsTasks[identifier]
	if !ok {
		return types.FileSystemTask{}, client.ErrTaskNotFound
	}

	return cloneFSTask(task), nil
}

// UpdateFileSystemTask updates the state of a filesystem task, or returns
// client.ErrTaskNotFound if it does not exist.
func (c *Client) UpdateFileSystemTask(ctx context.Context, identifier int64, payload types.FileSytemTaskUpdate) (types.FileSystemTask, error) {
	if err := c.checkError(ctx, "UpdateFileSystemTask"); err != nil {
		return types.FileSystemTask{}, err
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	task, ok := c.fsTasks[identifier]
	if !ok {
		return types.FileSystemTask{}, client.ErrTaskNotFound
	}

	if payload.State != "" {
		task.State = payload.State
	}
	c.fsTasks[identifier] = task

	return cloneFSTask(task), nil
}

// DeleteFileSystemTask removes a filesystem task and any associated hash
// result, or returns client.ErrTaskNotFound if the task does not exist.
func (c *Client) DeleteFileSystemTask(ctx context.Context, identifier int64) error {
	if err := c.checkError(ctx, "DeleteFileSystemTask"); err != nil {
		return err
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	if _, ok := c.fsTasks[identifier]; !ok {
		return client.ErrTaskNotFound
	}

	delete(c.fsTasks, identifier)
	delete(c.hashResults, identifier)
	return nil
}
