package foldershare

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"filesyncengine/internal/config"
	"filesyncengine/internal/link"
	"filesyncengine/internal/structuredlog"
)

const (
	// TransferBlockSize is the block stored in file metadata and requested
	// from peers. Sub-block hashes are never written to the journal.
	TransferBlockSize = 4 << 20
	// SubBlockSize is the in-flight slice used when a 4MB block differs and
	// the receiver still has the previous bytes for that block.
	SubBlockSize = 128 << 10
)

// FileBlock is one block in a file's metadata. Hash is lowercase hex SHA-256.
type FileBlock struct {
	Index  int    `json:"index"`
	Offset int64  `json:"offset"`
	Size   int    `json:"size"`
	Hash   string `json:"hash"`
}

type partialState struct {
	SHA256    string `json:"sha256"`
	Size      int64  `json:"size"`
	BlockSize int    `json:"blockSize"`
	Have      []int  `json:"have"`
}

type storedBlock struct {
	path   string
	offset int64
	size   int
}

type subHashList struct {
	Hashes []string `json:"hashes"`
}

type manifestBody struct {
	SHA256    string      `json:"sha256"`
	Size      int64       `json:"size"`
	BlockSize int         `json:"blockSize"`
	Blocks    []FileBlock `json:"blocks"`
}

// DescribeReader hashes r and returns its transfer block list.
func DescribeReader(r io.Reader, size int64) (string, int64, []FileBlock, error) {
	return blocksOf(r, size)
}

type cachedHash struct {
	size   int64
	mod    int64
	sha    string
	blocks []FileBlock
}

var hashCache sync.Map

// InspectFile hashes path and returns its transfer block list.
// Unchanged size and mtime reuse the previous hash so a quiet folder is not
// re-read on every scan.
func InspectFile(path string) (string, int64, []FileBlock, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", 0, nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return "", 0, nil, err
	}
	mod := info.ModTime().UnixNano()
	if cached, ok := hashCache.Load(path); ok {
		entry := cached.(cachedHash)
		if entry.size == info.Size() && entry.mod == mod {
			return entry.sha, entry.size, append([]FileBlock(nil), entry.blocks...), nil
		}
	}
	sha, size, blocks, err := blocksOf(file, info.Size())
	if err != nil {
		return "", 0, nil, err
	}
	hashCache.Store(path, cachedHash{size: size, mod: mod, sha: sha, blocks: append([]FileBlock(nil), blocks...)})
	return sha, size, blocks, nil
}

func blocksOf(r io.Reader, size int64) (string, int64, []FileBlock, error) {
	if size < 0 {
		return "", 0, nil, fmt.Errorf("negative size")
	}
	fileHash := sha256.New()
	if size == 0 {
		return hex.EncodeToString(fileHash.Sum(nil)), 0, nil, nil
	}
	buf := make([]byte, TransferBlockSize)
	var blocks []FileBlock
	var read int64
	for index := 0; read < size; index++ {
		want := TransferBlockSize
		if remain := size - read; remain < int64(want) {
			want = int(remain)
		}
		n, err := io.ReadFull(r, buf[:want])
		if err != nil {
			return "", 0, nil, err
		}
		_, _ = fileHash.Write(buf[:n])
		sum := sha256.Sum256(buf[:n])
		blocks = append(blocks, FileBlock{
			Index:  index,
			Offset: read,
			Size:   n,
			Hash:   hex.EncodeToString(sum[:]),
		})
		read += int64(n)
	}
	return hex.EncodeToString(fileHash.Sum(nil)), read, blocks, nil
}

func blocksFromBytes(payload []byte) []FileBlock {
	_, _, blocks, err := blocksOf(bytes.NewReader(payload), int64(len(payload)))
	if err != nil {
		return nil
	}
	return blocks
}

// SubHashes splits data into subSize pieces and returns each SHA-256 in hex.
// Callers compute this on the fly. The results are not stored.
func SubHashes(data []byte, subSize int) []string {
	hashes, err := HashSubs(bytes.NewReader(data), int64(len(data)), subSize)
	if err != nil {
		return nil
	}
	return hashes
}

// HashSubs hashes n bytes from r in subSize pieces using a fixed read buffer.
// The hashes are for the in-flight response only.
func HashSubs(r io.Reader, n int64, subSize int) ([]string, error) {
	if n < 0 {
		return nil, fmt.Errorf("negative length")
	}
	if n == 0 {
		return nil, nil
	}
	if subSize <= 0 {
		subSize = SubBlockSize
	}
	buf := make([]byte, 32<<10)
	var out []string
	remain := n
	for remain > 0 {
		take := int64(subSize)
		if take > remain {
			take = remain
		}
		hash := sha256.New()
		left := take
		for left > 0 {
			chunk := buf
			if int64(len(chunk)) > left {
				chunk = buf[:left]
			}
			if _, err := io.ReadFull(r, chunk); err != nil {
				return nil, err
			}
			_, _ = hash.Write(chunk)
			left -= int64(len(chunk))
		}
		out = append(out, hex.EncodeToString(hash.Sum(nil)))
		remain -= take
	}
	return out, nil
}

// preferSubRanges reports whether fetching the differing sub-ranges moves
// little enough data to beat one whole-block transfer. The cutoff is a
// quarter of the block: a few changed slices are a clear win, and a dense
// edit stays a single read so the only extra cost is the in-flight hash list.
func preferSubRanges(diffBytes, blockSize, ranges int) bool {
	if ranges <= 0 || diffBytes <= 0 || blockSize <= 0 || diffBytes >= blockSize {
		return false
	}
	return diffBytes*4 <= blockSize
}

func indexLocalBlocks(root string, byPath map[string]Entry) map[string]storedBlock {
	out := make(map[string]storedBlock)
	for rel, entry := range byPath {
		if entry.Deleted || len(entry.Blocks) == 0 {
			continue
		}
		target, ok := safeJoin(root, rel)
		if !ok {
			continue
		}
		for _, block := range entry.Blocks {
			key := block.Hash + ":" + strconv.Itoa(block.Size)
			if _, exists := out[key]; exists {
				continue
			}
			out[key] = storedBlock{path: target, offset: block.Offset, size: block.Size}
		}
	}
	return out
}

var errRemoteGone = errors.New("remote file is gone")

func discardPartial(target string) {
	_ = os.Remove(target + ".fse-sync-tmp")
	_ = os.Remove(target + ".fse-sync-state")
}

var abandonedDownloads sync.Map

func abandonDownload(target string) {
	if target == "" {
		return
	}
	abandonedDownloads.Store(target, true)
}

func clearAbandoned(target string) {
	abandonedDownloads.Delete(target)
}

func downloadAbandoned(target string) bool {
	_, ok := abandonedDownloads.Load(target)
	return ok
}

func downloadFile(ctx context.Context, peer config.PeerConfig, folder config.FolderConfig, entry Entry, target string, locals map[string]storedBlock, progress func(network, completed int64)) (int, int, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	var last error
	attempts := 1 + len(fileRetryBackoff)
	for attempt := 0; attempt < attempts; attempt++ {
		if ctx.Err() != nil {
			return 0, 0, ctx.Err()
		}
		if attempt > 0 {
			delay := fileRetryBackoff[attempt-1]
			structuredlog.Event("warn", "folder.sync.file_retry", "retrying file download", map[string]any{
				"folder":  folder.ID,
				"peer":    peer.ID,
				"path":    entry.Path,
				"attempt": attempt + 1,
				"error":   last.Error(),
			})
			time.Sleep(delay)
		}
		fetched, reused, err := downloadFileOnce(ctx, peer, folder.ID, entry, target, locals, progress)
		if err == nil {
			return fetched, reused, nil
		}
		if errors.Is(err, errRemoteGone) {
			discardPartial(target)
			return 0, 0, err
		}
		if errors.Is(err, errRemoteChanged) {
			if next, refreshErr := refreshRemoteEntry(ctx, peer, folder.ID, entry.Path); refreshErr == nil {
				entry = next
				discardPartial(target)
			}
		}
		last = err
	}
	return 0, 0, last
}

func downloadFileOnce(ctx context.Context, peer config.PeerConfig, folderID string, entry Entry, target string, locals map[string]storedBlock, progress func(network, completed int64)) (int, int, error) {
	fail := func(err error) (int, int, error) { return 0, 0, err }
	if entry.Size < 0 {
		return fail(fmt.Errorf("download %s: negative size", entry.Path))
	}
	ready, err := ensureBlocks(ctx, peer, folderID, entry)
	if err != nil {
		return fail(err)
	}
	entry = ready
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return fail(err)
	}
	tmp := target + ".fse-sync-tmp"
	statePath := target + ".fse-sync-state"
	if downloadAbandoned(target) {
		discardPartial(target)
		return fail(errRemoteGone)
	}
	if entry.Size == 0 {
		if err := os.WriteFile(tmp, nil, 0o644); err != nil {
			return fail(err)
		}
		if err := finishDownload(tmp, target, entry); err != nil {
			return fail(err)
		}
		_ = os.Remove(statePath)
		return 0, 0, nil
	}
	if err := validateBlocks(entry); err != nil {
		return fail(err)
	}
	have := loadPartial(statePath, tmp, entry)
	file, err := os.OpenFile(tmp, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return fail(err)
	}
	defer file.Close()
	if len(have) == 0 {
		if err := file.Truncate(0); err != nil {
			return fail(err)
		}
	}
	oldPath := ""
	if info, statErr := os.Stat(target); statErr == nil && info.Mode().IsRegular() {
		oldPath = target
	}
	var failed error
	var fetched, reused int
	completed := int64(0)
	emit := func(network, done int64) {
		if progress != nil {
			progress(network, done)
		}
	}
	for _, block := range entry.Blocks {
		if _, ok := have[block.Index]; ok {
			reused++
			completed += int64(block.Size)
			structuredlog.Event("info", "folder.sync.block", "verified block reused", map[string]any{
				"path": entry.Path, "index": block.Index, "reused": true,
			})
			continue
		}
		if ctx.Err() != nil {
			return fail(ctx.Err())
		}
		if downloadAbandoned(target) {
			discardPartial(target)
			return fail(errRemoteGone)
		}
		data, network, fetchErr := fetchBlock(ctx, peer, folderID, entry.Path, block, oldPath, locals)
		if fetchErr != nil {
			failed = fetchErr
			continue
		}
		if err := writeVerified(file, block, data); err != nil {
			failed = err
			continue
		}
		have[block.Index] = struct{}{}
		if err := savePartial(statePath, entry, have); err != nil {
			return fail(err)
		}
		if network == 0 {
			reused++
		} else {
			fetched++
		}
		completed += int64(block.Size)
		emit(network, completed)
	}
	emit(0, completed)
	if failed != nil {
		return fail(failed)
	}
	if err := file.Close(); err != nil {
		return fail(err)
	}
	if err := finishDownload(tmp, target, entry); err != nil {
		_ = os.Remove(statePath)
		return fail(err)
	}
	_ = os.Remove(statePath)
	return fetched, reused, nil
}

func ensureBlocks(ctx context.Context, peer config.PeerConfig, folderID string, entry Entry) (Entry, error) {
	if entry.Size == 0 || len(entry.Blocks) > 0 {
		return entry, nil
	}
	body, err := peerBytes(ctx, peer, "/v1/folder-manifest?folder="+url.QueryEscape(folderID)+"&path="+url.QueryEscape(entry.Path), 64<<20)
	if err != nil {
		return entry, err
	}
	var manifest manifestBody
	if err := json.Unmarshal(body, &manifest); err != nil {
		return entry, err
	}
	if manifest.BlockSize != TransferBlockSize {
		return entry, fmt.Errorf("download %s: manifest does not match journal", entry.Path)
	}
	if manifest.Size != entry.Size || (entry.SHA256 != "" && manifest.SHA256 != "" && !strings.EqualFold(manifest.SHA256, entry.SHA256)) {
		// The file grew or was rewritten after the journal snapshot. Use the
		// current manifest so the next block read is not capped at the old size.
		entry.Size = manifest.Size
		entry.SHA256 = manifest.SHA256
	}
	entry.Blocks = manifest.Blocks
	return entry, nil
}

func validateBlocks(entry Entry) error {
	if len(entry.Blocks) == 0 {
		return fmt.Errorf("download %s: missing block list", entry.Path)
	}
	var covered int64
	for i, block := range entry.Blocks {
		if block.Index != i || block.Offset != covered || block.Size <= 0 || block.Size > TransferBlockSize {
			return fmt.Errorf("download %s: block %d is not a %d-byte transfer block", entry.Path, block.Index, TransferBlockSize)
		}
		if i < len(entry.Blocks)-1 && block.Size != TransferBlockSize {
			return fmt.Errorf("download %s: short block %d is not last", entry.Path, block.Index)
		}
		if len(block.Hash) != 64 {
			return fmt.Errorf("download %s: block %d hash is not sha256", entry.Path, block.Index)
		}
		covered += int64(block.Size)
	}
	if covered != entry.Size {
		return fmt.Errorf("download %s: blocks cover %d bytes, want %d", entry.Path, covered, entry.Size)
	}
	return nil
}

func fetchBlock(ctx context.Context, peer config.PeerConfig, folderID, rel string, block FileBlock, oldPath string, locals map[string]storedBlock) ([]byte, int64, error) {
	if src, ok := locals[block.Hash+":"+strconv.Itoa(block.Size)]; ok {
		data, err := readFileRange(src.path, src.offset, src.size)
		if err == nil && hashEquals(data, block.Hash) {
			return data, 0, nil
		}
	}
	if data, network, ok := trySubBlock(ctx, peer, folderID, rel, block, oldPath); ok {
		return data, network, nil
	}
	data, err := fetchWholeBlock(ctx, peer, folderID, rel, block)
	if err != nil {
		return nil, 0, err
	}
	return data, int64(len(data)), nil
}

func trySubBlock(ctx context.Context, peer config.PeerConfig, folderID, rel string, block FileBlock, oldPath string) ([]byte, int64, bool) {
	if oldPath == "" || block.Size <= SubBlockSize {
		return nil, 0, false
	}
	old, err := readFileRange(oldPath, block.Offset, block.Size)
	if err != nil || len(old) != block.Size || hashEquals(old, block.Hash) {
		if err == nil && hashEquals(old, block.Hash) {
			return old, 0, true
		}
		return nil, 0, false
	}
	localSubs := SubHashes(old, SubBlockSize)
	remoteSubs, err := fetchSubHashes(ctx, peer, folderID, rel, block)
	if err != nil || len(remoteSubs) != len(localSubs) {
		return nil, 0, false
	}
	diff := make([]int, 0)
	diffBytes := 0
	for i := range remoteSubs {
		if strings.EqualFold(localSubs[i], remoteSubs[i]) {
			continue
		}
		diff = append(diff, i)
		diffBytes += subLength(block.Size, i)
	}
	if !preferSubRanges(diffBytes, block.Size, len(diff)) {
		return nil, 0, false
	}
	buf := append([]byte(nil), old...)
	moved := 0
	for _, i := range diff {
		piece, err := fetchSubRange(ctx, peer, folderID, rel, block, i)
		if err != nil || len(piece) != subLength(block.Size, i) {
			return nil, 0, false
		}
		sum := sha256.Sum256(piece)
		if !strings.EqualFold(hex.EncodeToString(sum[:]), remoteSubs[i]) {
			return nil, 0, false
		}
		copy(buf[i*SubBlockSize:], piece)
		moved += len(piece)
	}
	if !hashEquals(buf, block.Hash) {
		return nil, 0, false
	}
	return buf, int64(moved), true
}

func subLength(blockSize, index int) int {
	offset := index * SubBlockSize
	remain := blockSize - offset
	if remain < SubBlockSize {
		return remain
	}
	return SubBlockSize
}

var errRemoteChanged = errors.New("remote file changed during transfer")

func refreshRemoteEntry(ctx context.Context, peer config.PeerConfig, folderID, rel string) (Entry, error) {
	body, err := peerBytes(ctx, peer, "/v1/folder-manifest?folder="+url.QueryEscape(folderID)+"&path="+url.QueryEscape(rel), 64<<20)
	if err != nil {
		return Entry{}, err
	}
	var manifest manifestBody
	if err := json.Unmarshal(body, &manifest); err != nil {
		return Entry{}, err
	}
	return Entry{Path: rel, SHA256: manifest.SHA256, Size: manifest.Size, Blocks: manifest.Blocks, Revision: 1}, nil
}

func fetchWholeBlock(ctx context.Context, peer config.PeerConfig, folderID, rel string, block FileBlock) ([]byte, error) {
	limit := int64(block.Size)
	if limit < TransferBlockSize {
		limit = TransferBlockSize
	}
	body, err := peerBytes(ctx, peer, blockURL(folderID, rel, block, -1), limit)
	if err != nil {
		if strings.Contains(err.Error(), "response exceeds") {
			return nil, errRemoteChanged
		}
		return nil, err
	}
	if int64(len(body)) != int64(block.Size) || !hashEquals(body, block.Hash) {
		return nil, errRemoteChanged
	}
	structuredlog.Event("info", "folder.sync.block", "block fetched", map[string]any{
		"path": rel, "index": block.Index, "bytes": len(body), "reused": false,
	})
	return body, nil
}

func fetchSubHashes(ctx context.Context, peer config.PeerConfig, folderID, rel string, block FileBlock) ([]string, error) {
	endpoint := "/v1/folder-block-subhashes?folder=" + url.QueryEscape(folderID) +
		"&path=" + url.QueryEscape(rel) +
		"&index=" + strconv.Itoa(block.Index) +
		"&blockSize=" + strconv.Itoa(TransferBlockSize) +
		"&subSize=" + strconv.Itoa(SubBlockSize)
	body, err := peerBytes(ctx, peer, endpoint, 1<<20)
	if err != nil {
		return nil, err
	}
	var list subHashList
	if err := json.Unmarshal(body, &list); err != nil {
		return nil, err
	}
	return list.Hashes, nil
}

func fetchSubRange(ctx context.Context, peer config.PeerConfig, folderID, rel string, block FileBlock, sub int) ([]byte, error) {
	return peerBytes(ctx, peer, blockURL(folderID, rel, block, sub), int64(subLength(block.Size, sub)))
}

func blockURL(folderID, rel string, block FileBlock, sub int) string {
	endpoint := "/v1/folder-block?folder=" + url.QueryEscape(folderID) +
		"&path=" + url.QueryEscape(rel) +
		"&index=" + strconv.Itoa(block.Index) +
		"&blockSize=" + strconv.Itoa(TransferBlockSize)
	if sub >= 0 {
		endpoint += "&sub=" + strconv.Itoa(sub) + "&subSize=" + strconv.Itoa(SubBlockSize)
	}
	return endpoint
}

func peerBytes(ctx context.Context, peer config.PeerConfig, endpoint string, limit int64) ([]byte, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if limit < 0 {
		return nil, fmt.Errorf("negative read limit")
	}
	var body []byte
	// Bound a stuck dial, and honor cancel when the file was deleted or the
	// apply deadline passed. The journal poll does not use this context, so
	// one slow block cannot stop the next journal read.
	dialCtx := ctx
	var cancel context.CancelFunc
	if _, ok := ctx.Deadline(); !ok {
		dialCtx, cancel = context.WithTimeout(ctx, 45*time.Second)
		defer cancel()
	}
	_, err := link.Dial(dialCtx, peer, func(ctx context.Context, base string, client *http.Client) error {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+endpoint, nil)
		if err != nil {
			return err
		}
		req.Header.Set("X-FSE-API-Key", peer.APIKey)
		resp, err := client.Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		if resp.StatusCode == http.StatusNotFound {
			return errRemoteGone
		}
		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("GET %s: %s", endpoint, resp.Status)
		}
		read, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
		if err != nil {
			return err
		}
		if int64(len(read)) > limit {
			return fmt.Errorf("GET %s: response exceeds %d bytes", endpoint, limit)
		}
		body = read
		return nil
	})
	return body, err
}

func writeVerified(dst *os.File, block FileBlock, data []byte) error {
	if !hashEquals(data, block.Hash) {
		return fmt.Errorf("block %d checksum mismatch", block.Index)
	}
	if _, err := dst.WriteAt(data, block.Offset); err != nil {
		return err
	}
	return dst.Sync()
}

func hashEquals(data []byte, want string) bool {
	if len(want) != 64 {
		return false
	}
	sum := sha256.Sum256(data)
	return strings.EqualFold(hex.EncodeToString(sum[:]), want)
}

func readFileRange(path string, offset int64, size int) ([]byte, error) {
	if size < 0 {
		return nil, fmt.Errorf("negative range")
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	buf := make([]byte, size)
	if _, err := io.ReadFull(io.NewSectionReader(file, offset, int64(size)), buf); err != nil {
		return nil, err
	}
	return buf, nil
}

func loadPartial(statePath, tmp string, entry Entry) map[int]struct{} {
	claimed := map[int]struct{}{}
	data, err := os.ReadFile(statePath)
	matched := false
	if err == nil {
		var stored partialState
		if json.Unmarshal(data, &stored) == nil && stored.BlockSize == TransferBlockSize && stored.Size == entry.Size && strings.EqualFold(stored.SHA256, entry.SHA256) {
			matched = true
			for _, index := range stored.Have {
				claimed[index] = struct{}{}
			}
		}
	}
	if !matched {
		info, statErr := os.Stat(tmp)
		if statErr != nil {
			return map[int]struct{}{}
		}
		for _, block := range entry.Blocks {
			if block.Offset >= 0 && block.Size > 0 && block.Offset+int64(block.Size) <= info.Size() {
				claimed[block.Index] = struct{}{}
			}
		}
	}
	return confirmPartial(tmp, entry.Blocks, claimed)
}

func confirmPartial(tmp string, blocks []FileBlock, claimed map[int]struct{}) map[int]struct{} {
	if len(claimed) == 0 {
		return map[int]struct{}{}
	}
	file, err := os.Open(tmp)
	if err != nil {
		return map[int]struct{}{}
	}
	defer file.Close()
	out := make(map[int]struct{})
	for _, block := range blocks {
		if _, ok := claimed[block.Index]; !ok {
			continue
		}
		buf := make([]byte, block.Size)
		n, err := file.ReadAt(buf, block.Offset)
		if err != nil || n != block.Size || !hashEquals(buf, block.Hash) {
			continue
		}
		out[block.Index] = struct{}{}
	}
	return out
}

func savePartial(path string, entry Entry, have map[int]struct{}) error {
	indexes := make([]int, 0, len(have))
	for index := range have {
		indexes = append(indexes, index)
	}
	sort.Ints(indexes)
	stored := partialState{SHA256: entry.SHA256, Size: entry.Size, BlockSize: TransferBlockSize, Have: indexes}
	data, err := json.MarshalIndent(stored, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(data, '\n'), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
