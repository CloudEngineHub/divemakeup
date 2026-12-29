package launcher

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/web-casa/divemakeup/internal/buildflags"
	"github.com/web-casa/divemakeup/internal/config"
	"github.com/web-casa/divemakeup/internal/ipc"
)

// StartDownload validates the curated model, starts an asynchronous SHA-256-verified background
// download (installing the pinned llama-server runtime automatically if missing on Thin installs),
// and returns immediately so IPC calls never block on multi-GB transfers.
func (m *LocalLLMManager) StartDownload(modelID string, useMirror bool) (ipc.LocalLLMStatusPayload, error) {
	st, _, err := m.startDownloadInternal(modelID, useMirror)
	return st, err
}

func (m *LocalLLMManager) startDownloadInternal(modelID string, useMirror bool) (ipc.LocalLLMStatusPayload, chan struct{}, error) {
	spec, ok := config.LookupLocalModel(modelID)
	if !ok {
		return m.Status(), nil, errors.New(classifyLocalLLMError(errLocalUnknownModel))
	}
	if !isValidSHA256Hex(spec.GGUFSHA256) || (spec.MMProjFile != "" && !isValidSHA256Hex(spec.MMProjSHA256)) {
		return m.Status(), nil, errors.New(classifyLocalLLMError(errLocalSHA256Required))
	}
	// Store Strategy A (Apple 2.4.5(iv)/2.5.2 & Microsoft Store 10.2.7):
	// When external runtime binary downloads are disabled and no statically bundled llama-server
	// binary is present, reject downloading/extracting external executables fail-closed.
	if buildflags.DisableExternalRuntimeDownload {
		if rtBin, _ := m.resolveRuntimeBinary(); rtBin == "" {
			return m.Status(), nil, errors.New(classifyLocalLLMError(errLocalStoreExternalBinaryDisabled))
		}
	}
	modelsDir := filepath.Join(m.cacheDir, "models")
	// Pi P2-4: reject symlink cacheDir/modelsDir BEFORE MkdirAll so we never create dirs through symlinks.
	if err := ensureNonSymlinkIfExists(m.cacheDir); err != nil {
		return m.Status(), nil, errors.New(classifyLocalLLMError(err))
	}
	if err := ensureNonSymlinkIfExists(modelsDir); err != nil {
		return m.Status(), nil, errors.New(classifyLocalLLMError(err))
	}
	if err := os.MkdirAll(modelsDir, 0o700); err != nil {
		if isDiskFullError(err) {
			return m.Status(), nil, errors.New(classifyLocalLLMError(errLocalDiskFull))
		}
		return m.Status(), nil, errors.New(classifyLocalLLMError(errLocalDiskIO))
	}
	if err := ensureNonSymlinkDir(m.cacheDir); err != nil {
		return m.Status(), nil, errors.New(classifyLocalLLMError(err))
	}
	if err := ensureNonSymlinkDir(modelsDir); err != nil {
		return m.Status(), nil, errors.New(classifyLocalLLMError(err))
	}

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return m.Status(), nil, errors.New(classifyLocalLLMError(errLocalManagerClosed))
	}
	if m.downloadingID != "" {
		m.mu.Unlock()
		return m.Status(), nil, errors.New(classifyLocalLLMError(errLocalDownloadInProgress))
	}
	prevDone := m.activeWorkerDone
	m.mu.Unlock()

	if prevDone != nil {
		timer := time.NewTimer(2 * time.Second)
		select {
		case <-prevDone:
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
		case <-timer.C:
			return m.Status(), nil, errors.New(classifyLocalLLMError(errLocalDownloadInProgress))
		}
	}

	dlCtx, cancel := context.WithCancel(context.Background())
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		cancel()
		return m.Status(), nil, errors.New(classifyLocalLLMError(errLocalManagerClosed))
	}
	if m.downloadingID != "" || m.activeWorkerDone != nil {
		m.mu.Unlock()
		cancel()
		return m.Status(), nil, errors.New(classifyLocalLLMError(errLocalDownloadInProgress))
	}
	m.downloadGen++
	myGen := m.downloadGen
	doneCh := make(chan struct{})
	m.downloadingID = spec.ID
	m.downloadPercent = 0
	m.downloadStatus = "downloading"
	m.downloadCancel = cancel
	m.downloadDone = doneCh
	m.activeWorkerDone = doneCh
	m.lastErr = ""
	m.dlWg.Add(1)
	m.mu.Unlock()

	go func() {
		defer m.dlWg.Done()
		defer cancel()
		defer func() {
			m.mu.Lock()
			if m.activeWorkerDone == doneCh {
				m.activeWorkerDone = nil
			}
			if m.downloadDone == doneCh {
				m.downloadDone = nil
			}
			m.mu.Unlock()
			close(doneCh)
		}()
		err := m.runDownloadPipeline(dlCtx, myGen, spec, useMirror, modelsDir)
		m.mu.Lock()
		if m.downloadGen == myGen {
			m.downloadingID = ""
			m.downloadCancel = nil
			if err == nil {
				m.downloadPercent = 100
				m.downloadStatus = "ready"
				m.lastErr = ""
			} else if errors.Is(err, context.Canceled) {
				m.downloadPercent = 0
				m.downloadStatus = "cancelled"
				m.lastErr = ""
			} else {
				code := classifyLocalLLMError(err)
				m.downloadStatus = "error"
				m.lastErr = code
				m.logger.Warn("local_llm download failed", "model", spec.ID, "code", code)
			}
		}
		m.mu.Unlock()
	}()

	return m.Status(), doneCh, nil
}

// DownloadModel performs a synchronous curated model + runtime download (primarily for tests & CLI).
func (m *LocalLLMManager) DownloadModel(ctx context.Context, modelID string, useMirror bool) (ipc.LocalLLMStatusPayload, error) {
	_, doneCh, err := m.startDownloadInternal(modelID, useMirror)
	if err != nil {
		return m.Status(), err
	}
	select {
	case <-doneCh:
	case <-ctx.Done():
		m.CancelDownload()
		<-doneCh
		return m.Status(), ctx.Err()
	}
	st := m.Status()
	if st.ErrorText != "" {
		return st, errors.New(st.ErrorText)
	}
	if st.DownloadStatus == "cancelled" {
		return st, context.Canceled
	}
	return st, nil
}

type downloadJob struct {
	url       string
	dest      string
	sha256    string
	isArchive bool
	archive   string
	binDir    string
}

func (m *LocalLLMManager) setDownloadPercentIfGen(gen uint64, pct int) {
	if gen == 0 {
		return
	}
	if pct < 0 {
		pct = 0
	}
	if pct > 99 {
		pct = 99
	}
	m.mu.Lock()
	if m.downloadGen == gen && pct >= m.downloadPercent {
		m.downloadPercent = pct
	}
	m.mu.Unlock()
}

func (m *LocalLLMManager) isDownloadCancelled(gen uint64) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return true
	}
	return gen > 0 && m.downloadGen != gen
}

func (m *LocalLLMManager) runDownloadPipeline(ctx context.Context, gen uint64, spec config.LocalModelSpec, useMirror bool, modelsDir string) error {
	jobs := make([]downloadJob, 0, 3)

	// 1. On Thin installs lacking a healthy local llama-server binary, fetch & verify pinned MIT runtime.
	rtBin, rtBundled := m.resolveRuntimeBinary()
	needRuntime := rtBin == ""
	if rtBin != "" && !rtBundled {
		binDir := filepath.Dir(rtBin)
		if rErr := repairRuntimeSonames(ctx, binDir); rErr != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return ctxErr
			}
			m.logger.Warn("local_llm cached runtime soname repair failed; wiping and re-downloading", "err", rErr)
			if err := os.RemoveAll(binDir); err != nil {
				return fmt.Errorf("%w: wipe broken runtime bin dir", errLocalDiskIO)
			}
			needRuntime = true
		} else {
			if pErr := m.runRuntimeProbe(ctx, rtBin); pErr != nil {
				if ctxErr := ctx.Err(); ctxErr != nil {
					return ctxErr
				}
				m.logger.Warn("local_llm cached runtime probe failed; wiping and re-downloading", "err", pErr)
				if err := os.RemoveAll(binDir); err != nil {
					return fmt.Errorf("%w: wipe broken runtime bin dir", errLocalDiskIO)
				}
				needRuntime = true
			}
		}
	}
	if needRuntime {
		if buildflags.DisableExternalRuntimeDownload {
			return errLocalStoreExternalBinaryDisabled
		}
		rtSpec, supported := config.CuratedLlamaRuntime(runtime.GOOS, runtime.GOARCH)
		if !supported {
			return errLocalUnsupportedPlatform
		}
		binDir := filepath.Join(m.cacheDir, "bin")
		if err := ensureNonSymlinkIfExists(binDir); err != nil {
			return err
		}
		if err := os.MkdirAll(binDir, 0o700); err != nil {
			return wrapLocalLLMDiskIO("prepare bin dir", err)
		}
		if err := ensureNonSymlinkDir(binDir); err != nil {
			return err
		}
		jobs = append(jobs, downloadJob{
			url:       rtSpec.URL,
			dest:      filepath.Join(m.cacheDir, fmt.Sprintf("llama-%s-%s-%s.%s", rtSpec.Tag, rtSpec.OS, rtSpec.Arch, rtSpec.Archive)),
			sha256:    rtSpec.SHA256,
			isArchive: true,
			archive:   rtSpec.Archive,
			binDir:    binDir,
		})
	}

	// 2. Curated vision GGUF + mmproj files.
	ggufURL := spec.GGUFURL
	mmURL := spec.MMProjURL
	if useMirror {
		if spec.GGUFMirrorURL != "" {
			ggufURL = spec.GGUFMirrorURL
		}
		if spec.MMProjMirrorURL != "" {
			mmURL = spec.MMProjMirrorURL
		}
	}
	jobs = append(jobs, downloadJob{url: ggufURL, dest: filepath.Join(modelsDir, spec.GGUFFile), sha256: spec.GGUFSHA256})
	if spec.MMProjFile != "" && mmURL != "" {
		jobs = append(jobs, downloadJob{url: mmURL, dest: filepath.Join(modelsDir, spec.MMProjFile), sha256: spec.MMProjSHA256})
	}

	for idx, job := range jobs {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !job.isArchive {
			// Codex P0-1: NEVER skip download without verifying the existing file is non-symlink
			// AND matches the pinned 64-hex SHA-256 digest!
			ok, verr := verifyRegularFileSHA256Ctx(ctx, job.dest, job.sha256)
			if verr != nil {
				return verr
			}
			if ok {
				donePct := ((idx + 1) * 100) / len(jobs)
				m.setDownloadPercentIfGen(gen, donePct)
				continue
			}
		}
		if err := validateAllowedDownloadURL(job.url); err != nil {
			return err
		}
		if err := m.downloadFileAtomicGen(ctx, gen, job.url, job.dest, job.sha256, idx, len(jobs)); err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			if job.isArchive {
				_ = os.Remove(job.dest)
			}
			return err
		}
		if job.isArchive {
			err := extractLlamaRuntimeArchiveCtxWithProbe(ctx, job.dest, job.archive, job.binDir, m.probeFn)
			_ = os.Remove(job.dest)
			if err != nil {
				return err
			}
		}
		donePct := ((idx + 1) * 100) / len(jobs)
		m.setDownloadPercentIfGen(gen, donePct)
	}
	return nil
}

func isValidSHA256Hex(raw string) bool {
	s := strings.ToLower(strings.TrimSpace(raw))
	if len(s) != 64 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

func ensureNonSymlinkIfExists(dir string) error {
	clean := filepath.Clean(dir)
	fi, err := os.Lstat(clean)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("%w: lstat dir", errLocalDiskIO)
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return errLocalSymlinkBlocked
	}
	if !fi.IsDir() {
		return fmt.Errorf("%w: not a directory", errLocalDiskIO)
	}
	return nil
}

func ensureNonSymlinkDir(dir string) error {
	clean := filepath.Clean(dir)
	fi, err := os.Lstat(clean)
	if err != nil {
		return fmt.Errorf("%w: stat dir", errLocalDiskIO)
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return errLocalSymlinkBlocked
	}
	if !fi.IsDir() {
		return fmt.Errorf("%w: not a directory", errLocalDiskIO)
	}
	return nil
}

func rejectExistingSymlink(path string) error {
	fi, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("%w: lstat dest", errLocalDiskIO)
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return errLocalSymlinkBlocked
	}
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("%w: dest not regular file", errLocalDiskIO)
	}
	return nil
}

func hashRegularFileSHA256Ctx(ctx context.Context, path string) (string, bool, error) {
	if err := ctx.Err(); err != nil {
		return "", false, err
	}
	f, _, err := openRegularNoFollow(path)
	if err != nil {
		if os.IsNotExist(err) {
			return "", false, nil
		}
		return "", false, err
	}
	defer f.Close()
	h := sha256.New()
	buf := make([]byte, 128*1024)
	for {
		if err := ctx.Err(); err != nil {
			return "", false, err
		}
		n, rerr := f.Read(buf)
		if n > 0 {
			if _, werr := h.Write(buf[:n]); werr != nil {
				return "", false, fmt.Errorf("%w: hash existing", errLocalDiskIO)
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return "", false, ctxErr
			}
			return "", false, fmt.Errorf("%w: hash existing", errLocalDiskIO)
		}
	}
	if err := ctx.Err(); err != nil {
		return "", false, err
	}
	return hex.EncodeToString(h.Sum(nil)), true, nil
}

func verifyRegularFileSHA256Ctx(ctx context.Context, path, wantSHA string) (bool, error) {
	wantSHA = strings.ToLower(strings.TrimSpace(wantSHA))
	if !isValidSHA256Hex(wantSHA) {
		return false, errLocalSHA256Required
	}
	got, exists, err := hashRegularFileSHA256Ctx(ctx, path)
	if err != nil || !exists {
		return false, err
	}
	return got == wantSHA, nil
}

func verifyRegularFileSHA256(path, wantSHA string) (bool, error) {
	return verifyRegularFileSHA256Ctx(context.Background(), path, wantSHA)
}

type downloadResumeSidecar struct {
	TempName string `json:"temp_name"`
	SHA256   string `json:"sha256"`
	ETag     string `json:"etag,omitempty"`
}

func resumeSidecarPath(destDir, wantSHA string) string {
	return filepath.Join(destDir, ".dive-resume-"+wantSHA[:16]+".json")
}

func validateResumeTempName(name string) bool {
	if !strings.HasPrefix(name, ".dive-dl-") {
		return false
	}
	if strings.ContainsAny(name, `/\`) || strings.Contains(name, "..") {
		return false
	}
	return filepath.Base(name) == name
}

func readResumeSidecar(sidecarPath, wantSHA string) (downloadResumeSidecar, bool) {
	f, _, err := openRegularNoFollow(sidecarPath)
	if err != nil {
		return downloadResumeSidecar{}, false
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, 4096))
	if err != nil {
		return downloadResumeSidecar{}, false
	}
	var sc downloadResumeSidecar
	if err := json.Unmarshal(raw, &sc); err != nil {
		return downloadResumeSidecar{}, false
	}
	if strings.ToLower(strings.TrimSpace(sc.SHA256)) != wantSHA || !validateResumeTempName(sc.TempName) {
		return downloadResumeSidecar{}, false
	}
	return sc, true
}

func writeResumeSidecar(sidecarPath string, sc downloadResumeSidecar) error {
	dir := filepath.Dir(sidecarPath)
	if err := ensureNonSymlinkDir(dir); err != nil {
		return err
	}
	if err := rejectExistingSymlink(sidecarPath); err != nil {
		return err
	}
	raw, err := json.Marshal(sc)
	if err != nil {
		return fmt.Errorf("%w: marshal sidecar", errLocalDiskIO)
	}
	f, err := os.CreateTemp(dir, ".dive-sidecar-*")
	if err != nil {
		return wrapLocalLLMDiskIO("create sidecar temp", err)
	}
	tmp := f.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmp)
		}
	}()
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		return wrapLocalLLMDiskIO("chmod sidecar temp", err)
	}
	if _, err := f.Write(raw); err != nil {
		_ = f.Close()
		return wrapLocalLLMDiskIO("write sidecar temp", err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return wrapLocalLLMDiskIO("sync sidecar temp", err)
	}
	if err := f.Close(); err != nil {
		return wrapLocalLLMDiskIO("close sidecar temp", err)
	}
	if err := rejectExistingSymlink(sidecarPath); err != nil {
		return err
	}
	if err := os.Rename(tmp, sidecarPath); err != nil {
		return wrapLocalLLMDiskIO("rename sidecar", err)
	}
	cleanup = false
	return nil
}

func (m *LocalLLMManager) checkDiskSpace(destDir string, remainingBytes int64) error {
	if remainingBytes < 0 {
		remainingBytes = 0
	}
	rem := uint64(remainingBytes)
	if rem > math.MaxUint64-localDiskHeadroomBytes {
		return errLocalDiskFull
	}
	needed := rem + localDiskHeadroomBytes
	fn := m.diskFreeFn
	if fn == nil {
		fn = freeDiskBytes
	}
	avail, ok := fn(destDir)
	if !ok {
		return nil
	}
	if avail < needed {
		return errLocalDiskFull
	}
	return nil
}

var contentRangeRe = regexp.MustCompile(`^bytes (\d+)-(\d+)/(\d+)$`)

func parseContentRange(raw string, wantStart, contentLength int64) (int64, error) {
	mm := contentRangeRe.FindStringSubmatch(strings.TrimSpace(raw))
	if mm == nil {
		return 0, fmt.Errorf("%w: invalid Content-Range header", errLocalDiskIO)
	}
	start, err1 := strconv.ParseInt(mm[1], 10, 64)
	end, err2 := strconv.ParseInt(mm[2], 10, 64)
	total, err3 := strconv.ParseInt(mm[3], 10, 64)
	if err1 != nil || err2 != nil || err3 != nil || start != wantStart || end < start || total != end+1 || total > maxModelDownloadBytes {
		return 0, fmt.Errorf("%w: mismatched Content-Range header", errLocalDiskIO)
	}
	if contentLength > 0 && contentLength != total-wantStart {
		return 0, fmt.Errorf("%w: Content-Length mismatch for 206 response", errLocalDiskIO)
	}
	return total, nil
}

func (m *LocalLLMManager) downloadFileAtomic(ctx context.Context, rawURL, destPath, wantSHA string, idx, total int) error {
	return m.downloadFileAtomicGen(ctx, 0, rawURL, destPath, wantSHA, idx, total)
}

func (m *LocalLLMManager) downloadFileAtomicGen(ctx context.Context, gen uint64, rawURL, destPath, wantSHA string, idx, total int) error {
	wantSHA = strings.ToLower(strings.TrimSpace(wantSHA))
	if !isValidSHA256Hex(wantSHA) {
		return errLocalSHA256Required
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	destDir := filepath.Dir(destPath)
	if err := ensureNonSymlinkDir(destDir); err != nil {
		return err
	}
	if err := rejectExistingSymlink(destPath); err != nil {
		return err
	}
	if total <= 0 {
		total = 1
	}
	basePct := (idx * 100) / total
	m.setDownloadPercentIfGen(gen, basePct)

	scPath := resumeSidecarPath(destDir, wantSHA)
	var (
		f       *os.File
		tmpPath string
		offset  int64
		sc      downloadResumeSidecar
	)
	if loaded, ok := readResumeSidecar(scPath, wantSHA); ok {
		cand := filepath.Join(destDir, loaded.TempName)
		rf, rfi, oerr := openRegularRDWRNoFollow(cand)
		if oerr == nil && rfi.Size() > 0 && rfi.Size() < maxModelDownloadBytes {
			f = rf
			tmpPath = cand
			offset = rfi.Size()
			sc = loaded
		} else {
			if rf != nil {
				_ = rf.Close()
			}
			_ = os.Remove(scPath)
			if oerr == nil && validateResumeTempName(loaded.TempName) {
				_ = os.Remove(cand)
			}
		}
	}

	cleanupOnExit := false
	defer func() {
		if f != nil {
			_ = f.Close()
		}
		if cleanupOnExit {
			if tmpPath != "" {
				_ = os.Remove(tmpPath)
			}
			_ = os.Remove(scPath)
		}
	}()

	doGet := func(rangeStart int64, etag string) (*http.Response, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("User-Agent", "DiveMakeup/"+Version)
		if rangeStart > 0 {
			req.Header.Set("Range", fmt.Sprintf("bytes=%d-", rangeStart))
			if strings.TrimSpace(etag) != "" {
				req.Header.Set("If-Range", etag)
			}
		}
		return m.httpCli.Do(req)
	}

	resp, err := doGet(offset, sc.ETag)
	if err != nil {
		if m.isDownloadCancelled(gen) {
			cleanupOnExit = true
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		return err
	}
	stopClose := context.AfterFunc(ctx, func() { _ = resp.Body.Close() })

	if resp.StatusCode == http.StatusRequestedRangeNotSatisfiable && offset > 0 {
		stopClose()
		_ = resp.Body.Close()
		if err := f.Truncate(0); err != nil {
			cleanupOnExit = true
			return fmt.Errorf("%w: truncate temp after 416", errLocalDiskIO)
		}
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			cleanupOnExit = true
			return fmt.Errorf("%w: seek temp after 416", errLocalDiskIO)
		}
		offset = 0
		sc.ETag = ""
		_ = writeResumeSidecar(scPath, sc)

		resp, err = doGet(0, "")
		if err != nil {
			if m.isDownloadCancelled(gen) {
				cleanupOnExit = true
			}
			if ctxErr := ctx.Err(); ctxErr != nil {
				return ctxErr
			}
			return err
		}
		stopClose = context.AfterFunc(ctx, func() { _ = resp.Body.Close() })
	}
	defer func() {
		stopClose()
		_ = resp.Body.Close()
	}()

	h := sha256.New()
	var written int64
	var contentLen int64

	switch resp.StatusCode {
	case http.StatusPartialContent:
		if offset <= 0 {
			cleanupOnExit = true
			return localHTTPStatusError{Code: resp.StatusCode}
		}
		totalLen, perr := parseContentRange(resp.Header.Get("Content-Range"), offset, resp.ContentLength)
		if perr != nil {
			cleanupOnExit = true
			return perr
		}
		if err := m.checkDiskSpace(destDir, totalLen-offset); err != nil {
			return err
		}
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			return fmt.Errorf("%w: seek temp for resume hash", errLocalDiskIO)
		}
		if _, err := io.CopyN(h, f, offset); err != nil {
			if m.isDownloadCancelled(gen) {
				cleanupOnExit = true
			}
			return fmt.Errorf("%w: hash partial temp", errLocalDiskIO)
		}
		if _, err := f.Seek(offset, io.SeekStart); err != nil {
			return fmt.Errorf("%w: seek temp to offset", errLocalDiskIO)
		}
		if newETag := strings.TrimSpace(resp.Header.Get("ETag")); newETag != "" && newETag != sc.ETag {
			sc.ETag = newETag
			_ = writeResumeSidecar(scPath, sc)
		}
		written = offset
		contentLen = totalLen

	case http.StatusOK:
		if resp.ContentLength > maxModelDownloadBytes {
			return fmt.Errorf("%w: download exceeds size cap", errLocalDiskIO)
		}
		if resp.ContentLength > 0 {
			if err := m.checkDiskSpace(destDir, resp.ContentLength); err != nil {
				return err
			}
		}
		if f != nil {
			if err := f.Truncate(0); err != nil {
				cleanupOnExit = true
				return fmt.Errorf("%w: truncate temp", errLocalDiskIO)
			}
			if _, err := f.Seek(0, io.SeekStart); err != nil {
				cleanupOnExit = true
				return fmt.Errorf("%w: seek temp", errLocalDiskIO)
			}
		} else {
			// Codex P0-1: Create an exclusive random temporary file via os.CreateTemp (O_CREATE|O_EXCL)
			// instead of opening a fixed .part path that could be pre-planted as a symlink.
			nf, err := os.CreateTemp(destDir, ".dive-dl-*")
			if err != nil {
				return wrapLocalLLMDiskIO("create temp", err)
			}
			_ = nf.Chmod(0o600)
			f = nf
			tmpPath = nf.Name()
		}
		sc = downloadResumeSidecar{
			TempName: filepath.Base(tmpPath),
			SHA256:   wantSHA,
			ETag:     strings.TrimSpace(resp.Header.Get("ETag")),
		}
		if err := writeResumeSidecar(scPath, sc); err != nil {
			cleanupOnExit = true
			return err
		}
		written = 0
		contentLen = resp.ContentLength

	default:
		if m.isDownloadCancelled(gen) {
			cleanupOnExit = true
		}
		return localHTTPStatusError{Code: resp.StatusCode}
	}

	if err := ctx.Err(); err != nil {
		if m.isDownloadCancelled(gen) {
			cleanupOnExit = true
		}
		return err
	}

	w := io.MultiWriter(f, h)
	buf := make([]byte, 128*1024)
	for {
		if err := ctx.Err(); err != nil {
			if m.isDownloadCancelled(gen) {
				cleanupOnExit = true
			}
			return err
		}
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			if err := ctx.Err(); err != nil {
				if m.isDownloadCancelled(gen) {
					cleanupOnExit = true
				}
				return err
			}
			if written+int64(n) > maxModelDownloadBytes {
				cleanupOnExit = true
				return fmt.Errorf("%w: download exceeds size cap", errLocalDiskIO)
			}
			if _, werr := w.Write(buf[:n]); werr != nil {
				return wrapLocalLLMDiskIO("write temp", werr)
			}
			written += int64(n)
			if contentLen > 0 {
				pct := int((written * 100) / contentLen)
				overall := (idx*100 + pct) / total
				m.setDownloadPercentIfGen(gen, overall)
			} else {
				m.setDownloadPercentIfGen(gen, basePct)
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			if m.isDownloadCancelled(gen) {
				cleanupOnExit = true
			}
			if ctxErr := ctx.Err(); ctxErr != nil {
				return ctxErr
			}
			return rerr
		}
	}
	if err := f.Sync(); err != nil {
		return wrapLocalLLMDiskIO("sync temp", err)
	}
	closeErr := f.Close()
	f = nil
	if closeErr != nil {
		return wrapLocalLLMDiskIO("close temp", closeErr)
	}
	if err := ctx.Err(); err != nil {
		if m.isDownloadCancelled(gen) {
			cleanupOnExit = true
		}
		return err
	}
	gotSHA := hex.EncodeToString(h.Sum(nil))
	if gotSHA != wantSHA {
		cleanupOnExit = true
		return errLocalSHA256Mismatch
	}
	if err := ensureNonSymlinkDir(destDir); err != nil {
		return err
	}
	if err := rejectExistingSymlink(destPath); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		if m.isDownloadCancelled(gen) {
			cleanupOnExit = true
		}
		return err
	}
	if err := os.Rename(tmpPath, destPath); err != nil {
		return wrapLocalLLMDiskIO("rename dest", err)
	}
	tmpPath = ""
	_ = os.Remove(scPath)
	return nil
}

func isWantedRuntimeAsset(base string) bool {
	low := strings.ToLower(base)
	if low == "llama-server" || low == "llama-server.exe" || low == "license" || strings.HasPrefix(low, "license-") {
		return true
	}
	return strings.HasSuffix(low, ".dylib") || strings.HasSuffix(low, ".dll") || strings.Contains(low, ".so")
}

func safeRuntimeTargetName(entryName string) (string, bool) {
	cleaned := strings.ReplaceAll(entryName, "\\", "/")
	if strings.HasPrefix(cleaned, "/") || strings.Contains(cleaned, "..") {
		return "", false
	}
	base := filepath.Base(cleaned)
	if base == "" || base == "." || base == ".." || strings.ContainsAny(base, `/\`) {
		return "", false
	}
	if !isWantedRuntimeAsset(base) {
		return "", false
	}
	return base, true
}

// siblingLinkTarget accepts a symlink target only if it is a bare, wanted file name in the same directory.
func siblingLinkTarget(linkname string) (string, bool) {
	if strings.ContainsAny(linkname, `/\`) {
		return "", false
	}
	return safeRuntimeTargetName(linkname)
}

// resolveArchiveLink follows name through links to a regular file extracted from the same archive,
// bounded to maxRuntimeSymlinkHops hops. Dangling links, cycles, and >4-hop chains report false.
func resolveArchiveLink(name string, links map[string]string, extracted map[string]bool) (string, bool) {
	cur := name
	visited := map[string]bool{cur: true}
	for range maxRuntimeSymlinkHops {
		next, ok := links[cur]
		if !ok {
			return "", false
		}
		if extracted[next] {
			return next, true
		}
		if visited[next] {
			return "", false
		}
		visited[next] = true
		cur = next
	}
	return "", false
}

func isNativeExecutableMagic(magic []byte) bool {
	if len(magic) >= 4 {
		// ELF
		if magic[0] == 0x7f && magic[1] == 'E' && magic[2] == 'L' && magic[3] == 'F' {
			return true
		}
		// Mach-O 32/64 LE/BE & Fat/Universal
		b := string(magic[:4])
		switch b {
		case "\xfe\xed\xfa\xcf", "\xcf\xfa\xed\xfe", "\xfe\xed\xfa\xce", "\xce\xfa\xed\xfe", "\xca\xfe\xba\xbe", "\xbe\xba\xfe\xca":
			return true
		}
	}
	// Windows PE (MZ)
	if len(magic) >= 2 && magic[0] == 'M' && magic[1] == 'Z' {
		return true
	}
	return false
}

func sanitizedRuntimeProbeEnv(binDir string) []string {
	allow := map[string]bool{
		"PATH":       true,
		"HOME":       true,
		"USER":       true,
		"LOGNAME":    true,
		"TMPDIR":     true,
		"TEMP":       true,
		"TMP":        true,
		"SYSTEMROOT": true,
		"WINDIR":     true,
		"LANG":       true,
		"LC_ALL":     true,
	}
	env := make([]string, 0, len(allow)+2)
	for _, kv := range os.Environ() {
		k, _, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		if allow[strings.ToUpper(k)] {
			env = append(env, kv)
		}
	}
	if runtime.GOOS == "darwin" {
		env = append(env, "DYLD_LIBRARY_PATH="+binDir)
	} else if runtime.GOOS != "windows" {
		env = append(env, "LD_LIBRARY_PATH="+binDir)
	}
	return env
}

// probeLlamaRuntimeBinary validates the extracted llama-server binary:
//   - rejects symlinks, non-regular files, and `#!` shebang scripts fail-closed
//   - for native ELF / Mach-O / PE binaries, executes `--version` with a 5s timeout in a sanitized
//     minimal environment setting LD_LIBRARY_PATH / DYLD_LIBRARY_PATH strictly to the sibling dir
//   - synthetic placeholder bytes (e.g. unit test fixtures) skip execution
func (m *LocalLLMManager) runRuntimeProbe(ctx context.Context, binPath string) error {
	probe := m.probeFn
	if probe == nil {
		probe = probeLlamaRuntimeBinary
	}
	return probe(ctx, binPath)
}

func probeLlamaRuntimeBinary(ctx context.Context, binPath string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	f, _, err := openRegularNoFollow(binPath)
	if err != nil {
		return errLocalRuntimeProbeFailed
	}
	magic := make([]byte, 4)
	n, _ := io.ReadFull(f, magic)
	_ = f.Close()
	magic = magic[:n]
	if n >= 2 && magic[0] == '#' && magic[1] == '!' {
		return fmt.Errorf("%w: shebang script forbidden", errLocalRuntimeProbeFailed)
	}
	if !isNativeExecutableMagic(magic) {
		return nil
	}
	probeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	binDir := filepath.Dir(binPath)
	cmd := exec.CommandContext(probeCtx, binPath, "--version")
	cmd.Dir = binDir
	cmd.Env = sanitizedRuntimeProbeEnv(binDir)
	configureLocalLLMCmd(cmd)
	if err := cmd.Run(); err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		return fmt.Errorf("%w: --version exit error", errLocalRuntimeProbeFailed)
	}
	return nil
}

type runtimeManifest struct {
	Files map[string]string `json:"files"`
}

func writeRuntimeManifest(binDir string, hashes map[string]string) error {
	raw, err := json.MarshalIndent(runtimeManifest{Files: hashes}, "", "  ")
	if err != nil {
		return fmt.Errorf("%w: marshal runtime manifest", errLocalDiskIO)
	}
	dst := filepath.Join(binDir, runtimeManifestFilename)
	if err := rejectExistingSymlink(dst); err != nil {
		return err
	}
	out, err := os.CreateTemp(binDir, ".manifest-*")
	if err != nil {
		return wrapLocalLLMDiskIO("create runtime manifest temp", err)
	}
	tmp := out.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmp)
		}
	}()
	if err := out.Chmod(0o600); err != nil {
		_ = out.Close()
		return wrapLocalLLMDiskIO("chmod runtime manifest", err)
	}
	if _, err := out.Write(raw); err != nil {
		_ = out.Close()
		return wrapLocalLLMDiskIO("write runtime manifest", err)
	}
	if err := out.Sync(); err != nil {
		_ = out.Close()
		return wrapLocalLLMDiskIO("sync runtime manifest", err)
	}
	if err := out.Close(); err != nil {
		return wrapLocalLLMDiskIO("close runtime manifest", err)
	}
	if err := os.Rename(tmp, dst); err != nil {
		return wrapLocalLLMDiskIO("rename runtime manifest", err)
	}
	cleanup = false
	return nil
}

var (
	versionedSORe    = regexp.MustCompile(`^(lib[A-Za-z0-9_+-]+\.so\.[0-9]+)\.[0-9]+(?:\.[0-9]+)*$`)
	versionedDylibRe = regexp.MustCompile(`^(lib[A-Za-z0-9_+-]+\.[0-9]+)\.[0-9]+(?:\.[0-9]+)*\.dylib$`)
)

// runtimeSoname maps libllama.so.1.2.0 to libllama.so.1 (and libllama.1.2.0.dylib to libllama.1.dylib),
// the name llama-server asks the dynamic loader for.
func runtimeSoname(file string) (string, bool) {
	if m := versionedSORe.FindStringSubmatch(file); m != nil {
		return m[1], true
	}
	if m := versionedDylibRe.FindStringSubmatch(file); m != nil {
		return m[1] + ".dylib", true
	}
	return "", false
}

func verifyRuntimeManifestCtx(ctx context.Context, binDir string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := ensureNonSymlinkDir(binDir); err != nil {
		return err
	}
	manPath := filepath.Join(binDir, runtimeManifestFilename)
	f, _, err := openRegularNoFollow(manPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	raw, rerr := io.ReadAll(io.LimitReader(f, 1<<20))
	_ = f.Close()
	if rerr != nil {
		return fmt.Errorf("%w: read runtime manifest", errLocalDiskIO)
	}
	var man runtimeManifest
	if err := json.Unmarshal(raw, &man); err != nil || len(man.Files) == 0 {
		return errLocalSHA256Mismatch
	}
	if _, ok := man.Files[llamaServerBinaryName()]; !ok {
		return errLocalSHA256Mismatch
	}

	keys := make([]string, 0, len(man.Files))
	for k := range man.Files {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	verified := make(map[string]string, len(man.Files))
	for _, name := range keys {
		if err := ctx.Err(); err != nil {
			return err
		}
		if name == "" || name == "." || name == ".." || strings.ContainsAny(name, `/\`) || filepath.Base(name) != name {
			return errLocalSHA256Mismatch
		}
		wantSHA := strings.ToLower(strings.TrimSpace(man.Files[name]))
		if !isValidSHA256Hex(wantSHA) {
			return errLocalSHA256Mismatch
		}
		ok, verr := verifyRegularFileSHA256Ctx(ctx, filepath.Join(binDir, name), wantSHA)
		if verr != nil {
			return verr
		}
		if !ok {
			return errLocalSHA256Mismatch
		}
		verified[name] = wantSHA
	}

	sonameCandidates := map[string]map[string]bool{}
	for name, sha := range verified {
		if soname, ok := runtimeSoname(name); ok {
			if _, alreadyVerified := verified[soname]; !alreadyVerified {
				if sonameCandidates[soname] == nil {
					sonameCandidates[soname] = map[string]bool{}
				}
				sonameCandidates[soname][sha] = true
			}
		}
	}
	if len(sonameCandidates) == 0 {
		return nil
	}
	sonames := make([]string, 0, len(sonameCandidates))
	for s := range sonameCandidates {
		sonames = append(sonames, s)
	}
	sort.Strings(sonames)
	needsRefresh := false
	for _, soname := range sonames {
		if err := ctx.Err(); err != nil {
			return err
		}
		got, exists, herr := hashRegularFileSHA256Ctx(ctx, filepath.Join(binDir, soname))
		if herr != nil {
			return herr
		}
		if !exists {
			continue
		}
		if !sonameCandidates[soname][got] {
			return errLocalSHA256Mismatch
		}
		verified[soname] = got
		needsRefresh = true
	}
	if needsRefresh {
		if err := writeRuntimeManifest(binDir, verified); err != nil {
			return err
		}
	}
	return nil
}

// repairRuntimeSonames restores library names missing from runtimes downloaded by versions that dropped
// the archive's symlinks. The versioned files are present there, so nothing is downloaded again.
func repairRuntimeSonames(ctx context.Context, binDir string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := ensureNonSymlinkDir(binDir); err != nil {
		return err
	}
	entries, err := os.ReadDir(binDir)
	if err != nil {
		return fmt.Errorf("%w: read bin dir", errLocalDiskIO)
	}
	const maxBytes = int64(maxExtractedRuntimeMB) * 1024 * 1024
	var totalBytes int64
	for _, e := range entries {
		if e.Type().IsRegular() {
			if info, ierr := e.Info(); ierr == nil {
				totalBytes += info.Size()
			}
		}
	}
	for _, e := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		soname, ok := runtimeSoname(e.Name())
		if !ok || !e.Type().IsRegular() {
			continue
		}
		dst := filepath.Join(binDir, soname)
		if _, err := os.Lstat(dst); err == nil {
			continue
		} else if !os.IsNotExist(err) {
			return fmt.Errorf("%w: lstat runtime library", errLocalDiskIO)
		}
		n, err := copyRuntimeLibrary(ctx, filepath.Join(binDir, e.Name()), dst, maxBytes-totalBytes)
		if err != nil {
			return err
		}
		totalBytes += n
	}
	return nil
}

func copyRuntimeLibrary(ctx context.Context, src, dst string, remainingBudget int64) (int64, error) {
	dstDir := filepath.Dir(dst)
	if err := ensureNonSymlinkDir(dstDir); err != nil {
		return 0, err
	}
	if err := rejectExistingSymlink(dst); err != nil {
		return 0, err
	}
	in, sfi, err := openRegularNoFollow(src)
	if err != nil {
		return 0, err
	}
	defer in.Close()
	if sfi.Size() > remainingBudget {
		return 0, errors.New("local_llm: runtime directory exceeded safety size limit")
	}
	out, err := os.CreateTemp(dstDir, ".extract-*")
	if err != nil {
		return 0, wrapLocalLLMDiskIO("create runtime library temp", err)
	}
	defer func() { _ = os.Remove(out.Name()) }() // no-op once renamed
	if err := out.Chmod(0o700); err != nil {
		_ = out.Close()
		return 0, wrapLocalLLMDiskIO("chmod runtime library temp", err)
	}
	n, err := copyWithContext(ctx, out, io.LimitReader(in, remainingBudget+1))
	if err != nil {
		_ = out.Close()
		return 0, err
	}
	if n > remainingBudget {
		_ = out.Close()
		return 0, errors.New("local_llm: runtime directory exceeded safety size limit")
	}
	if err := out.Sync(); err != nil {
		_ = out.Close()
		return 0, wrapLocalLLMDiskIO("sync runtime library temp", err)
	}
	if err := out.Close(); err != nil {
		return 0, wrapLocalLLMDiskIO("close runtime library temp", err)
	}
	if err := ensureNonSymlinkDir(dstDir); err != nil {
		return 0, err
	}
	if err := rejectExistingSymlink(dst); err != nil {
		return 0, err
	}
	if err := os.Rename(out.Name(), dst); err != nil {
		return 0, wrapLocalLLMDiskIO("rename runtime library", err)
	}
	return n, nil
}

func copyWithContext(ctx context.Context, dst io.Writer, src io.Reader) (int64, error) {
	buf := make([]byte, 64*1024)
	var total int64
	for {
		if err := ctx.Err(); err != nil {
			return total, err
		}
		n, rerr := src.Read(buf)
		if n > 0 {
			if err := ctx.Err(); err != nil {
				return total, err
			}
			wn, werr := dst.Write(buf[:n])
			total += int64(wn)
			if werr != nil {
				return total, wrapLocalLLMDiskIO("write extract temp", werr)
			}
			if wn != n {
				return total, fmt.Errorf("%w: short write extract temp", errLocalDiskIO)
			}
		}
		if rerr == io.EOF {
			return total, nil
		}
		if rerr != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return total, ctxErr
			}
			return total, fmt.Errorf("%w: read extract stream", errLocalDiskIO)
		}
	}
}

func extractLlamaRuntimeArchive(archivePath, kind, destBinDir string) error {
	return extractLlamaRuntimeArchiveCtxWithProbe(context.Background(), archivePath, kind, destBinDir, nil)
}

func extractLlamaRuntimeArchiveCtx(ctx context.Context, archivePath, kind, destBinDir string) error {
	return extractLlamaRuntimeArchiveCtxWithProbe(ctx, archivePath, kind, destBinDir, nil)
}

func extractLlamaRuntimeArchiveCtxWithProbe(ctx context.Context, archivePath, kind, destBinDir string, probeFn func(context.Context, string) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := ensureNonSymlinkIfExists(destBinDir); err != nil {
		return err
	}
	parentDir := filepath.Dir(filepath.Clean(destBinDir))
	if err := ensureNonSymlinkIfExists(parentDir); err != nil {
		return err
	}
	if err := os.MkdirAll(parentDir, 0o700); err != nil {
		return wrapLocalLLMDiskIO("mkdir bin parent", err)
	}
	if err := ensureNonSymlinkDir(parentDir); err != nil {
		return err
	}
	stageDir, err := os.MkdirTemp(parentDir, ".bin-stage-*")
	if err != nil {
		return wrapLocalLLMDiskIO("create runtime staging dir", err)
	}
	cleanupStage := true
	defer func() {
		if cleanupStage {
			_ = os.RemoveAll(stageDir)
		}
	}()
	if err := os.Chmod(stageDir, 0o700); err != nil {
		return wrapLocalLLMDiskIO("chmod runtime staging dir", err)
	}

	var totalBytes int64
	const maxBytes = int64(maxExtractedRuntimeMB) * 1024 * 1024
	foundServer := false
	serverName := llamaServerBinaryName()
	seenLower := map[string]string{}
	links := map[string]string{}
	extracted := map[string]bool{}
	fileHashes := map[string]string{}

	checkCollision := func(base string) error {
		low := strings.ToLower(base)
		if prev, exists := seenLower[low]; exists && prev != base {
			return fmt.Errorf("local_llm: case-insensitive filename collision in runtime archive: %s vs %s", prev, base)
		}
		seenLower[low] = base
		return nil
	}

	recordLink := func(name, linkTarget string) error {
		target, targetOK := siblingLinkTarget(linkTarget)
		if !targetOK {
			// Skip unsafe/out-of-directory links cleanly without creating symlinks on disk.
			return nil
		}
		if err := checkCollision(name); err != nil {
			return err
		}
		if _, exists := links[name]; !exists && len(links) >= maxRuntimeArchiveSymlinks {
			return errors.New("local_llm: runtime archive exceeded symlink limit")
		}
		links[name] = target
		return nil
	}

	writeFile := func(name string, r io.Reader, execPerm bool) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		// Codex P1-2 / Pi P2-3 / ZCode P2-1: write into private staging dir via exclusive temp file + atomic rename.
		if err := ensureNonSymlinkDir(stageDir); err != nil {
			return err
		}
		dst := filepath.Join(stageDir, name)
		if err := rejectExistingSymlink(dst); err != nil {
			return err
		}
		perm := os.FileMode(0o600)
		if execPerm {
			perm = 0o700
		}
		out, err := os.CreateTemp(stageDir, ".extract-*")
		if err != nil {
			return wrapLocalLLMDiskIO("create extract temp", err)
		}
		tmpPath := out.Name()
		cleanup := true
		defer func() {
			if cleanup {
				_ = os.Remove(tmpPath)
			}
		}()
		if err := out.Chmod(perm); err != nil {
			_ = out.Close()
			return wrapLocalLLMDiskIO("chmod extract temp", err)
		}
		lr := io.LimitReader(r, maxBytes-totalBytes+1)
		h := sha256.New()
		n, err := copyWithContext(ctx, io.MultiWriter(out, h), lr)
		if err != nil {
			_ = out.Close()
			return err
		}
		totalBytes += n
		if totalBytes > maxBytes {
			_ = out.Close()
			return errors.New("local_llm: runtime archive exceeded safety size limit")
		}
		if err := out.Sync(); err != nil {
			_ = out.Close()
			return wrapLocalLLMDiskIO("sync extract temp", err)
		}
		if err := out.Close(); err != nil {
			return wrapLocalLLMDiskIO("close extract temp", err)
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := ensureNonSymlinkDir(stageDir); err != nil {
			return err
		}
		if err := rejectExistingSymlink(dst); err != nil {
			return err
		}
		if err := os.Rename(tmpPath, dst); err != nil {
			return wrapLocalLLMDiskIO("rename extracted file", err)
		}
		cleanup = false
		fileHashes[name] = hex.EncodeToString(h.Sum(nil))
		if strings.EqualFold(name, serverName) {
			foundServer = true
		}
		return nil
	}

	switch kind {
	case "zip":
		zr, err := zip.OpenReader(archivePath)
		if err != nil {
			return fmt.Errorf("local_llm: open zip: %w", err)
		}
		defer zr.Close()
		for _, zf := range zr.File {
			if err := ctx.Err(); err != nil {
				return err
			}
			if zf.Mode()&os.ModeSymlink != 0 {
				name, nameOK := safeRuntimeTargetName(zf.Name)
				if !nameOK {
					continue
				}
				rc, err := zf.Open()
				if err != nil {
					return err
				}
				rawTarget, rerr := io.ReadAll(io.LimitReader(rc, 4096))
				_ = rc.Close()
				if rerr != nil {
					return rerr
				}
				if err := recordLink(name, strings.TrimSpace(string(rawTarget))); err != nil {
					return err
				}
				continue
			}
			if zf.FileInfo().IsDir() {
				continue
			}
			base, ok := safeRuntimeTargetName(zf.Name)
			if !ok {
				continue
			}
			if err := checkCollision(base); err != nil {
				return err
			}
			rc, err := zf.Open()
			if err != nil {
				return err
			}
			werr := writeFile(base, rc, strings.EqualFold(base, serverName))
			_ = rc.Close()
			if werr != nil {
				return werr
			}
			extracted[base] = true
		}
	case "tar.gz":
		f, err := os.Open(archivePath)
		if err != nil {
			return err
		}
		defer f.Close()
		gz, err := gzip.NewReader(f)
		if err != nil {
			return fmt.Errorf("local_llm: open gzip: %w", err)
		}
		defer gz.Close()
		tr := tar.NewReader(gz)
		for {
			if err := ctx.Err(); err != nil {
				return err
			}
			hdr, err := tr.Next()
			if err == io.EOF {
				break
			}
			if err != nil {
				return fmt.Errorf("local_llm: read tar: %w", err)
			}
			if hdr.Typeflag == tar.TypeSymlink {
				name, nameOK := safeRuntimeTargetName(hdr.Name)
				if !nameOK {
					continue
				}
				if err := recordLink(name, hdr.Linkname); err != nil {
					return err
				}
				continue
			}
			if hdr.Typeflag != tar.TypeReg && hdr.Typeflag != tar.TypeRegA {
				continue
			}
			base, ok := safeRuntimeTargetName(hdr.Name)
			if !ok {
				continue
			}
			if err := checkCollision(base); err != nil {
				return err
			}
			if err := writeFile(base, tr, strings.EqualFold(base, serverName) || (hdr.Mode&0o111 != 0)); err != nil {
				return err
			}
			extracted[base] = true
		}
	default:
		return fmt.Errorf("local_llm: unsupported archive format %q", kind)
	}

	// Materialize validated intra-directory symlinks as regular files (shared for tar.gz and zip).
	// Keep `extracted` strictly as archive regular files so hop depth <= maxRuntimeSymlinkHops is exact.
	materialized := make([]string, 0, len(extracted)+len(links))
	for name := range extracted {
		materialized = append(materialized, name)
	}
	names := make([]string, 0, len(links))
	for name := range links {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		target, ok := resolveArchiveLink(name, links, extracted)
		if !ok || extracted[name] {
			continue
		}
		src, _, err := openRegularNoFollow(filepath.Join(stageDir, target))
		if err != nil {
			return fmt.Errorf("%w: open link target", errLocalDiskIO)
		}
		err = writeFile(name, src, true)
		_ = src.Close()
		if err != nil {
			return err
		}
		materialized = append(materialized, name)
	}

	if err := ctx.Err(); err != nil {
		return err
	}
	if !foundServer {
		return fmt.Errorf("local_llm: verified archive did not contain %s", serverName)
	}

	probe := probeFn
	if probe == nil {
		probe = probeLlamaRuntimeBinary
	}
	if err := probe(ctx, filepath.Join(stageDir, serverName)); err != nil {
		return err
	}
	if err := writeRuntimeManifest(stageDir, fileHashes); err != nil {
		return err
	}

	if err := ctx.Err(); err != nil {
		return err
	}
	if err := ensureNonSymlinkIfExists(destBinDir); err != nil {
		return err
	}
	if _, statErr := os.Lstat(destBinDir); statErr == nil {
		// Reject any pre-planted symlinks inside an existing destBinDir before replacing it.
		for _, name := range materialized {
			if err := rejectExistingSymlink(filepath.Join(destBinDir, name)); err != nil {
				return err
			}
		}
		suffix, rerr := randHex12()
		if rerr != nil {
			return fmt.Errorf("%w: generate backup dir suffix", errLocalDiskIO)
		}
		oldDir := filepath.Join(parentDir, ".bin-old-"+suffix)
		if err := os.Rename(destBinDir, oldDir); err != nil {
			return wrapLocalLLMDiskIO("backup existing runtime bin dir", err)
		}
		if err := os.Rename(stageDir, destBinDir); err != nil {
			_ = os.Rename(oldDir, destBinDir)
			return wrapLocalLLMDiskIO("swap staged runtime bin dir", err)
		}
		cleanupStage = false
		_ = os.RemoveAll(oldDir)
		return nil
	} else if !os.IsNotExist(statErr) {
		return fmt.Errorf("%w: lstat dest bin dir", errLocalDiskIO)
	}

	if err := os.Rename(stageDir, destBinDir); err != nil {
		return wrapLocalLLMDiskIO("commit staged runtime bin dir", err)
	}
	cleanupStage = false
	return nil
}

// CancelDownload aborts an active model download cleanly, clears UI progress immediately,
// and waits boundedly (up to 500ms) for the worker goroutine to exit.
func (m *LocalLLMManager) CancelDownload() ipc.LocalLLMStatusPayload {
	m.mu.Lock()
	if m.closed || (m.downloadCancel == nil && m.activeWorkerDone == nil) {
		m.mu.Unlock()
		return m.Status()
	}
	cancel := m.downloadCancel
	doneCh := m.downloadDone
	m.downloadGen++
	m.downloadingID = ""
	m.downloadPercent = 0
	m.downloadCancel = nil
	m.downloadDone = nil
	m.downloadStatus = "cancelled"
	m.lastErr = ""
	m.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if doneCh != nil {
		timer := time.NewTimer(500 * time.Millisecond)
		select {
		case <-doneCh:
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
		case <-timer.C:
		}
	}
	return m.Status()
}
