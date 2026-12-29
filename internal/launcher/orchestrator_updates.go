package launcher

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/web-casa/divemakeup/internal/domain"
)

const (
	maxExecTaskPromptBytes        = 64 * 1024
	maxResumeBootPromptBytes      = 2048
	maxResumeFollowupPromptRunes  = 4096
	maxRuntimeStdinBootstrapBytes = 128 * 1024
	maxExecTaskStepsLimit         = 35
	defaultExecTaskSteps          = 15
	maxRuntimeStdoutBytes         = 256 * 1024
	maxCheckpointBytes            = 256 * 1024
	maxCheckpointMetaBytes        = 16 * 1024
	maxRetainedExecCheckpoints    = 5
	maxExecTaskIDLen              = 52
	execCheckpointsSubdir         = "exec-checkpoints"
)

// execCheckpointMeta stores launcher-authoritative sidecar metadata alongside <taskID>.json
// without mutating the runtime-consumed checkpoint payload.
type execCheckpointMeta struct {
	SchemaVersion    int      `json:"schema_version"`
	TaskID           string   `json:"task_id"`
	OwnerPrincipalID string   `json:"owner_principal_id"`
	ShareMode        string   `json:"share_mode"`
	DisplayIDs       []string `json:"display_ids,omitempty"`
	BaseStepSeq      int      `json:"base_step_seq"`
}

// runtimeCheckpointStep mirrors Classic Engine step transcript entries for fail-closed validation.
type runtimeCheckpointStep struct {
	Seq        int    `json:"seq"`
	ActionID   string `json:"action_id"`
	ActionKind string `json:"action_kind"`
	Summary    string `json:"summary"`
	Outcome    string `json:"outcome"`
	Verified   bool   `json:"verified"`
}

// runtimeCheckpointMirror mirrors both current classic.CheckpointState fields (task_id/prompt/next_seq/transcript)
// and schema-v1 aliases (schema_version/original_prompt/step_seq/completed_steps) for fail-closed validation.
// Raw JSON bytes are preserved verbatim when persisting and passing -classic-resume-checkpoint to dive-runtime.
type runtimeCheckpointMirror struct {
	SchemaVersion          int                     `json:"schema_version,omitempty"`
	TaskID                 string                  `json:"task_id"`
	Prompt                 string                  `json:"prompt,omitempty"`
	OriginalPrompt         string                  `json:"original_prompt,omitempty"`
	NextSeq                int                     `json:"next_seq,omitempty"`
	StepSeq                int                     `json:"step_seq,omitempty"`
	Transcript             []runtimeCheckpointStep `json:"transcript,omitempty"`
	CompletedSteps         []runtimeCheckpointStep `json:"completed_steps,omitempty"`
	HasAmbiguousPending    *bool                   `json:"has_ambiguous_pending"`
	SafeToResume           *bool                   `json:"safe_to_resume"`
	ConsecutiveUnchanged   int                     `json:"consecutive_unchanged,omitempty"`
	SameActionUnchanged    int                     `json:"same_action_unchanged,omitempty"`
	LastUnchangedActionKey string                  `json:"last_unchanged_action_key,omitempty"`
	LastOpenedBrowser      string                  `json:"last_opened_browser,omitempty"`
}

func (c runtimeCheckpointMirror) effectivePrompt() string {
	if p := strings.TrimSpace(c.Prompt); p != "" {
		return p
	}
	return strings.TrimSpace(c.OriginalPrompt)
}

func (c runtimeCheckpointMirror) effectiveNextSeq() int {
	if c.NextSeq != 0 {
		return c.NextSeq
	}
	return c.StepSeq
}

func truncateUTF8Bytes(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	var b strings.Builder
	b.Grow(maxBytes)
	used := 0
	for _, r := range s {
		n := utf8.RuneLen(r)
		if n < 0 {
			continue
		}
		if used+n > maxBytes {
			break
		}
		b.WriteRune(r)
		used += n
	}
	return b.String()
}

func truncateRunes(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	count := 0
	for i := range s {
		if count == maxRunes {
			return s[:i]
		}
		count++
	}
	return s
}

func isDiscretePointerClickKind(kind domain.ActionKind) bool {
	return kind == domain.ActionClick || kind == domain.ActionDoubleClick || kind == domain.ActionRightClick
}

func clampExecMaxSteps(maxSteps int) int {
	if maxSteps <= 0 {
		return defaultExecTaskSteps
	}
	if maxSteps > maxExecTaskStepsLimit {
		return maxExecTaskStepsLimit
	}
	return maxSteps
}

func isSafeExecTaskID(id string) bool {
	if len(id) == 0 || len(id) > maxExecTaskIDLen {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-' {
			continue
		}
		return false
	}
	return true
}

func validateCheckpointSteps(steps []runtimeCheckpointStep, effectiveSeq int, cp runtimeCheckpointMirror) error {
	maxSeq := 0
	for _, st := range steps {
		if st.Seq <= 0 || st.Seq <= maxSeq {
			return errors.New("launcher: checkpoint step sequence is invalid")
		}
		maxSeq = st.Seq
		switch st.Outcome {
		case "verified":
			if !st.Verified {
				return errors.New("launcher: checkpoint contains unverified step")
			}
		case "submitted":
			if !st.Verified {
				return errors.New("launcher: checkpoint contains unconfirmed submitted step")
			}
		case "submitted_no_visual_delta":
			if st.Verified || !isDiscretePointerClickKind(domain.ActionKind(st.ActionKind)) {
				return errors.New("launcher: checkpoint contains inconsistent no-delta step")
			}
		case "submitted_soft_unchanged":
			if st.Verified || domain.ActionKind(st.ActionKind) != domain.ActionScroll {
				return errors.New("launcher: checkpoint contains inconsistent soft-unchanged step")
			}
		case "rejected", "failed":
			// Non-ambiguous terminal step outcomes.
		default:
			return errors.New("launcher: checkpoint contains unknown or ambiguous step outcome")
		}
	}
	if maxSeq > 0 && effectiveSeq <= maxSeq {
		return errors.New("launcher: checkpoint next sequence regresses behind completed steps")
	}
	if len(steps) > 0 {
		lastOutcome := steps[len(steps)-1].Outcome
		if lastOutcome == "submitted_no_visual_delta" || lastOutcome == "submitted_soft_unchanged" {
			if cp.ConsecutiveUnchanged < 1 || strings.TrimSpace(cp.LastUnchangedActionKey) == "" {
				return errors.New("launcher: checkpoint trailing no-delta step missing unchanged state")
			}
		}
	}
	return nil
}

func validateExecCheckpointJSON(raw json.RawMessage, expectedTaskID string) (runtimeCheckpointMirror, []byte, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return runtimeCheckpointMirror{}, nil, errors.New("launcher: empty checkpoint payload")
	}
	if len(trimmed) > maxCheckpointBytes {
		return runtimeCheckpointMirror{}, nil, errors.New("launcher: checkpoint payload exceeds size limit")
	}
	if trimmed[0] != '{' {
		return runtimeCheckpointMirror{}, nil, errors.New("launcher: checkpoint payload must be a JSON object")
	}
	var cp runtimeCheckpointMirror
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	if err := dec.Decode(&cp); err != nil {
		return runtimeCheckpointMirror{}, nil, errors.New("launcher: invalid checkpoint JSON")
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return runtimeCheckpointMirror{}, nil, errors.New("launcher: checkpoint JSON has trailing data")
	}
	if cp.SchemaVersion != 0 && cp.SchemaVersion != 1 {
		return runtimeCheckpointMirror{}, nil, errors.New("launcher: unsupported checkpoint schema version")
	}
	if !isSafeExecTaskID(cp.TaskID) {
		return runtimeCheckpointMirror{}, nil, errors.New("launcher: invalid checkpoint task id")
	}
	if expectedTaskID != "" && cp.TaskID != expectedTaskID {
		return runtimeCheckpointMirror{}, nil, errors.New("launcher: checkpoint task id mismatch")
	}
	if cp.effectivePrompt() == "" {
		return runtimeCheckpointMirror{}, nil, errors.New("launcher: checkpoint missing original prompt")
	}
	if cp.NextSeq < 0 || cp.StepSeq < 0 {
		return runtimeCheckpointMirror{}, nil, errors.New("launcher: invalid checkpoint step sequence")
	}
	effectiveSeq := cp.effectiveNextSeq()
	if effectiveSeq < 1 {
		return runtimeCheckpointMirror{}, nil, errors.New("launcher: invalid checkpoint step sequence")
	}
	if cp.HasAmbiguousPending == nil || cp.SafeToResume == nil {
		return runtimeCheckpointMirror{}, nil, errors.New("launcher: checkpoint missing safety flags")
	}
	if *cp.HasAmbiguousPending || !*cp.SafeToResume {
		return runtimeCheckpointMirror{}, nil, errors.New("launcher: checkpoint is not safe to resume")
	}
	if cp.ConsecutiveUnchanged < 0 || cp.SameActionUnchanged < 0 {
		return runtimeCheckpointMirror{}, nil, errors.New("launcher: checkpoint unchanged counters must be non-negative")
	}
	if len(cp.Transcript) > 0 {
		if err := validateCheckpointSteps(cp.Transcript, effectiveSeq, cp); err != nil {
			return runtimeCheckpointMirror{}, nil, err
		}
	}
	if len(cp.CompletedSteps) > 0 {
		if err := validateCheckpointSteps(cp.CompletedSteps, effectiveSeq, cp); err != nil {
			return runtimeCheckpointMirror{}, nil, err
		}
	}
	if strings.TrimSpace(cp.LastOpenedBrowser) != "" {
		if _, err := domain.ValidateOpenURLBrowserTarget(cp.LastOpenedBrowser, runtime.GOOS); err != nil {
			return runtimeCheckpointMirror{}, nil, fmt.Errorf("launcher: invalid checkpoint last_opened_browser: %w", err)
		}
	}
	return cp, trimmed, nil
}

func (o *Orchestrator) execCheckpointsDir() (string, error) {
	if strings.TrimSpace(o.stateDir) == "" {
		return "", errors.New("launcher: state directory is not configured")
	}
	return filepath.Join(o.stateDir, execCheckpointsSubdir), nil
}

func (o *Orchestrator) checkpointPathForTask(taskID string) (string, error) {
	if !isSafeExecTaskID(taskID) {
		return "", errors.New("launcher: invalid task id for checkpoint")
	}
	dir, err := o.execCheckpointsDir()
	if err != nil {
		return "", err
	}
	p := filepath.Join(dir, taskID+".json")
	if filepath.Clean(filepath.Dir(p)) != filepath.Clean(dir) || !strings.HasSuffix(p, ".json") || strings.HasSuffix(p, ".meta.json") {
		return "", errors.New("launcher: invalid checkpoint path")
	}
	return p, nil
}

func (o *Orchestrator) checkpointMetaPathForTask(taskID string) (string, error) {
	if !isSafeExecTaskID(taskID) {
		return "", errors.New("launcher: invalid task id for checkpoint metadata")
	}
	dir, err := o.execCheckpointsDir()
	if err != nil {
		return "", err
	}
	p := filepath.Join(dir, taskID+".meta.json")
	if filepath.Clean(filepath.Dir(p)) != filepath.Clean(dir) || !strings.HasSuffix(p, ".meta.json") {
		return "", errors.New("launcher: invalid checkpoint metadata path")
	}
	return p, nil
}

func writeFileAtomic0600(dir, pattern, targetPath string, data []byte) error {
	if fi, lErr := os.Lstat(targetPath); lErr == nil {
		if fi.Mode()&os.ModeSymlink != 0 || !fi.Mode().IsRegular() {
			return errors.New("launcher: checkpoint target must be a regular non-symlink file")
		}
	} else if !errors.Is(lErr, os.ErrNotExist) {
		return fmt.Errorf("launcher: stat checkpoint target: %w", lErr)
	}

	tmp, err := os.CreateTemp(dir, pattern)
	if err != nil {
		return fmt.Errorf("launcher: create temp checkpoint: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("launcher: chmod temp checkpoint: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("launcher: write temp checkpoint: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("launcher: sync temp checkpoint: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("launcher: close temp checkpoint: %w", err)
	}
	if err := os.Rename(tmpName, targetPath); err != nil {
		return fmt.Errorf("launcher: publish checkpoint: %w", err)
	}
	cleanup = false
	return nil
}

func pruneExecCheckpoints(dir string, keepMax int, protectPath string) {
	if keepMax <= 0 {
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	type ckptEntry struct {
		path    string
		modTime time.Time
		protect bool
	}
	cleanProtect := filepath.Clean(protectPath)
	files := make([]ckptEntry, 0, len(entries))
	for _, e := range entries {
		name := e.Name()
		if !strings.HasSuffix(name, ".json") || strings.HasSuffix(name, ".meta.json") {
			continue
		}
		if e.Type()&os.ModeSymlink != 0 {
			continue
		}
		fullPath := filepath.Join(dir, name)
		fi, err := os.Lstat(fullPath)
		if err != nil || fi.Mode()&os.ModeSymlink != 0 || !fi.Mode().IsRegular() {
			continue
		}
		files = append(files, ckptEntry{
			path:    fullPath,
			modTime: fi.ModTime(),
			protect: protectPath != "" && filepath.Clean(fullPath) == cleanProtect,
		})
	}
	if len(files) <= keepMax {
		return
	}
	slices.SortFunc(files, func(a, b ckptEntry) int {
		if a.protect != b.protect {
			if a.protect {
				return -1
			}
			return 1
		}
		if !a.modTime.Equal(b.modTime) {
			if a.modTime.After(b.modTime) {
				return -1
			}
			return 1
		}
		return strings.Compare(b.path, a.path)
	})
	for _, f := range files[keepMax:] {
		_ = os.Remove(f.path)
		_ = os.Remove(strings.TrimSuffix(f.path, ".json") + ".meta.json")
	}
}

func (o *Orchestrator) writeExecCheckpointAtomic(taskID string, raw json.RawMessage, meta execCheckpointMeta) error {
	cp, validatedRaw, err := validateExecCheckpointJSON(raw, taskID)
	if err != nil {
		return err
	}
	ownerID := strings.TrimSpace(meta.OwnerPrincipalID)
	if ownerID == "" {
		return errors.New("launcher: checkpoint owner_principal_id is required")
	}
	shareMode, displayIDs, _, err := normalizeExecTaskParams(meta.ShareMode, meta.DisplayIDs, 0)
	if err != nil {
		return err
	}
	cleanMeta := execCheckpointMeta{
		SchemaVersion:    1,
		TaskID:           taskID,
		OwnerPrincipalID: ownerID,
		ShareMode:        shareMode,
		DisplayIDs:       displayIDs,
		BaseStepSeq:      cp.effectiveNextSeq() - 1,
	}
	metaBytes, err := json.Marshal(cleanMeta)
	if err != nil {
		return fmt.Errorf("launcher: encode checkpoint metadata: %w", err)
	}
	if len(metaBytes) > maxCheckpointMetaBytes {
		return errors.New("launcher: checkpoint metadata exceeds size limit")
	}

	dir, err := o.execCheckpointsDir()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("launcher: create checkpoint dir: %w", err)
	}
	dirInfo, err := os.Lstat(dir)
	if err != nil || dirInfo.Mode()&os.ModeSymlink != 0 || !dirInfo.IsDir() {
		return errors.New("launcher: checkpoint directory must not be a symlink")
	}
	if runtime.GOOS != "windows" {
		_ = os.Chmod(dir, 0o700)
	}
	targetPath, err := o.checkpointPathForTask(taskID)
	if err != nil {
		return err
	}
	metaPath, err := o.checkpointMetaPathForTask(taskID)
	if err != nil {
		return err
	}
	// Publish sidecar metadata before checkpoint JSON so a checkpoint file never exists without its sidecar.
	if err := writeFileAtomic0600(dir, ".ckpt-meta-*.tmp", metaPath, metaBytes); err != nil {
		return err
	}
	if err := writeFileAtomic0600(dir, ".ckpt-*.tmp", targetPath, validatedRaw); err != nil {
		_ = os.Remove(metaPath)
		return err
	}
	pruneExecCheckpoints(dir, maxRetainedExecCheckpoints, targetPath)
	return nil
}

func (o *Orchestrator) deleteExecCheckpoint(taskID string) {
	if !isSafeExecTaskID(taskID) {
		return
	}
	dir, err := o.execCheckpointsDir()
	if err != nil {
		return
	}
	dirInfo, err := os.Lstat(dir)
	if err != nil || dirInfo.Mode()&os.ModeSymlink != 0 || !dirInfo.IsDir() {
		return
	}
	if p, err := o.checkpointPathForTask(taskID); err == nil {
		_ = os.Remove(p)
	}
	if mp, err := o.checkpointMetaPathForTask(taskID); err == nil {
		_ = os.Remove(mp)
	}
}

func (o *Orchestrator) loadAndValidateExecCheckpoint(taskID string) (string, runtimeCheckpointMirror, execCheckpointMeta, error) {
	if !isSafeExecTaskID(taskID) {
		return "", runtimeCheckpointMirror{}, execCheckpointMeta{}, errors.New("launcher: invalid resume task id")
	}
	dir, err := o.execCheckpointsDir()
	if err != nil {
		return "", runtimeCheckpointMirror{}, execCheckpointMeta{}, err
	}
	dirInfo, err := os.Lstat(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", runtimeCheckpointMirror{}, execCheckpointMeta{}, errors.New("launcher: checkpoint not found")
		}
		return "", runtimeCheckpointMirror{}, execCheckpointMeta{}, errors.New("launcher: checkpoint directory unavailable")
	}
	if dirInfo.Mode()&os.ModeSymlink != 0 || !dirInfo.IsDir() {
		return "", runtimeCheckpointMirror{}, execCheckpointMeta{}, errors.New("launcher: checkpoint directory must not be a symlink")
	}
	path, err := o.checkpointPathForTask(taskID)
	if err != nil {
		return "", runtimeCheckpointMirror{}, execCheckpointMeta{}, err
	}
	f, fi, err := openRegularNoFollow(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", runtimeCheckpointMirror{}, execCheckpointMeta{}, errors.New("launcher: checkpoint not found")
		}
		if errors.Is(err, errLocalSymlinkBlocked) {
			return "", runtimeCheckpointMirror{}, execCheckpointMeta{}, errors.New("launcher: checkpoint must not be a symlink")
		}
		return "", runtimeCheckpointMirror{}, execCheckpointMeta{}, errors.New("launcher: unable to open checkpoint")
	}
	defer func() { _ = f.Close() }()
	if fi.Size() <= 0 || fi.Size() > maxCheckpointBytes {
		return "", runtimeCheckpointMirror{}, execCheckpointMeta{}, errors.New("launcher: checkpoint file size is invalid")
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxCheckpointBytes+1))
	if err != nil {
		return "", runtimeCheckpointMirror{}, execCheckpointMeta{}, errors.New("launcher: unable to read checkpoint")
	}
	cp, _, err := validateExecCheckpointJSON(raw, taskID)
	if err != nil {
		return "", runtimeCheckpointMirror{}, execCheckpointMeta{}, err
	}

	metaPath, err := o.checkpointMetaPathForTask(taskID)
	if err != nil {
		return "", runtimeCheckpointMirror{}, execCheckpointMeta{}, err
	}
	mf, mfi, err := openRegularNoFollow(metaPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", runtimeCheckpointMirror{}, execCheckpointMeta{}, errors.New("launcher: checkpoint metadata not found")
		}
		if errors.Is(err, errLocalSymlinkBlocked) {
			return "", runtimeCheckpointMirror{}, execCheckpointMeta{}, errors.New("launcher: checkpoint metadata must not be a symlink")
		}
		return "", runtimeCheckpointMirror{}, execCheckpointMeta{}, errors.New("launcher: unable to open checkpoint metadata")
	}
	defer func() { _ = mf.Close() }()
	if mfi.Size() <= 0 || mfi.Size() > maxCheckpointMetaBytes {
		return "", runtimeCheckpointMirror{}, execCheckpointMeta{}, errors.New("launcher: checkpoint metadata size is invalid")
	}
	metaRaw, err := io.ReadAll(io.LimitReader(mf, maxCheckpointMetaBytes+1))
	if err != nil {
		return "", runtimeCheckpointMirror{}, execCheckpointMeta{}, errors.New("launcher: unable to read checkpoint metadata")
	}
	trimmedMeta := bytes.TrimSpace(metaRaw)
	if len(trimmedMeta) == 0 || len(trimmedMeta) > maxCheckpointMetaBytes || trimmedMeta[0] != '{' {
		return "", runtimeCheckpointMirror{}, execCheckpointMeta{}, errors.New("launcher: invalid checkpoint metadata JSON")
	}
	var meta execCheckpointMeta
	mdec := json.NewDecoder(bytes.NewReader(trimmedMeta))
	if err := mdec.Decode(&meta); err != nil {
		return "", runtimeCheckpointMirror{}, execCheckpointMeta{}, errors.New("launcher: invalid checkpoint metadata JSON")
	}
	var trailing any
	if err := mdec.Decode(&trailing); err != io.EOF {
		return "", runtimeCheckpointMirror{}, execCheckpointMeta{}, errors.New("launcher: checkpoint metadata JSON has trailing data")
	}
	if meta.SchemaVersion != 1 || meta.TaskID != taskID {
		return "", runtimeCheckpointMirror{}, execCheckpointMeta{}, errors.New("launcher: checkpoint metadata mismatch")
	}
	meta.OwnerPrincipalID = strings.TrimSpace(meta.OwnerPrincipalID)
	if meta.OwnerPrincipalID == "" {
		return "", runtimeCheckpointMirror{}, execCheckpointMeta{}, errors.New("launcher: checkpoint metadata missing owner")
	}
	normMode, normIDs, _, err := normalizeExecTaskParams(meta.ShareMode, meta.DisplayIDs, 0)
	if err != nil {
		return "", runtimeCheckpointMirror{}, execCheckpointMeta{}, errors.New("launcher: invalid checkpoint metadata share scope")
	}
	meta.ShareMode = normMode
	meta.DisplayIDs = normIDs
	if meta.BaseStepSeq < 0 || meta.BaseStepSeq != cp.effectiveNextSeq()-1 {
		return "", runtimeCheckpointMirror{}, execCheckpointMeta{}, errors.New("launcher: checkpoint metadata base_step_seq mismatch")
	}
	return path, cp, meta, nil
}

func (o *Orchestrator) isExecCheckpointResumable(taskID, ownerPrincipalID string) bool {
	if ownerPrincipalID == "" {
		return false
	}
	_, _, meta, err := o.loadAndValidateExecCheckpoint(taskID)
	return err == nil && meta.OwnerPrincipalID == ownerPrincipalID
}

func resolveResumeShareScope(meta execCheckpointMeta, reqShareMode string, reqDisplayIDs []string) (string, []string, error) {
	origMode, origIDs, _, err := normalizeExecTaskParams(meta.ShareMode, meta.DisplayIDs, 0)
	if err != nil {
		return "", nil, err
	}
	rawReqMode := strings.ToLower(strings.TrimSpace(reqShareMode))
	var cleanedReqIDs []string
	for _, id := range reqDisplayIDs {
		if trimmed := strings.TrimSpace(id); trimmed != "" {
			cleanedReqIDs = append(cleanedReqIDs, trimmed)
		}
	}
	if rawReqMode == "" && len(cleanedReqIDs) == 0 {
		return origMode, slices.Clone(origIDs), nil
	}
	effReqMode := rawReqMode
	if effReqMode == "" {
		effReqMode = origMode
	}
	if len(origIDs) > 0 && len(cleanedReqIDs) == 0 {
		cleanedReqIDs = slices.Clone(origIDs)
	}
	normReqMode, normReqIDs, _, err := normalizeExecTaskParams(effReqMode, cleanedReqIDs, 0)
	if err != nil {
		return "", nil, err
	}
	if origMode != "follow_active" && normReqMode == "follow_active" {
		return "", nil, errors.New("launcher: resume cannot widen share_mode beyond original checkpoint authorization")
	}
	if len(origIDs) > 0 {
		allowed := make(map[string]struct{}, len(origIDs))
		for _, id := range origIDs {
			allowed[id] = struct{}{}
		}
		for _, id := range normReqIDs {
			if _, ok := allowed[id]; !ok {
				return "", nil, errors.New("launcher: resume cannot widen display_ids beyond original checkpoint authorization")
			}
		}
	}
	return normReqMode, normReqIDs, nil
}

type execTaskLaunchParams struct {
	taskID               string
	sourceResumeTaskID   string
	baseStepSeq          int
	prompt               string
	followupPrompt       string
	resumeCheckpointPath string
	shareMode            string
	displayIDs           []string
	maxSteps             int
	uiPID                int
	appPID               int
	hasPointer           bool
	pointerX             float64
	pointerY             float64
	redInk               *domain.RedInkAnnotation
}

func normalizeExecTaskParams(shareMode string, displayIDs []string, maxSteps int) (string, []string, int, error) {
	sm := strings.ToLower(strings.TrimSpace(shareMode))
	if sm == "" {
		sm = "follow_active"
	}
	switch sm {
	case "follow_active", "pinned_display", "explicit_displays":
	default:
		return "", nil, 0, fmt.Errorf("launcher: invalid share_mode %q", sm)
	}
	var cleanedIDs []string
	for _, id := range displayIDs {
		if trimmed := strings.TrimSpace(id); trimmed != "" {
			cleanedIDs = append(cleanedIDs, trimmed)
		}
	}
	if sm != "follow_active" && len(cleanedIDs) == 0 {
		return "", nil, 0, errors.New("launcher: display_ids required for pinned_display/explicit_displays")
	}
	ms := maxSteps
	if ms <= 0 {
		ms = defaultExecTaskSteps
	}
	if ms > maxExecTaskStepsLimit {
		ms = maxExecTaskStepsLimit
	}
	return sm, cleanedIDs, ms, nil
}

const maxPruneTaskListLimit = 200

func (o *Orchestrator) listDurableUnfinishedTaskIDs(ctx context.Context) (map[string]struct{}, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if o.durableUnfinishedTasksFn != nil {
		ids, err := o.durableUnfinishedTasksFn(ctx)
		if err != nil {
			return nil, err
		}
		out := make(map[string]struct{}, len(ids))
		for _, id := range ids {
			if isSafeExecTaskID(id) {
				out[id] = struct{}{}
			}
		}
		return out, nil
	}
	o.mu.Lock()
	hb := o.hostedBroker
	o.mu.Unlock()
	if hb == nil || hb.Store() == nil {
		return nil, errors.New("launcher: broker unavailable; cannot verify durable unfinished tasks before pruning checkpoints")
	}
	callCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	tasks, err := hb.Store().ListTasks(callCtx, "", maxPruneTaskListLimit)
	if err != nil {
		return nil, fmt.Errorf("launcher: query durable unfinished tasks: %w", err)
	}
	if len(tasks) >= maxPruneTaskListLimit {
		return nil, fmt.Errorf("launcher: durable task list reached limit (%d); refusing to prune checkpoints", maxPruneTaskListLimit)
	}
	out := make(map[string]struct{})
	for _, t := range tasks {
		switch strings.ToLower(strings.TrimSpace(string(t.Status))) {
		case "active", "paused", "queued":
			if isSafeExecTaskID(t.ID) {
				out[t.ID] = struct{}{}
			}
		}
	}
	return out, nil
}

func (o *Orchestrator) pruneCompletedCheckpoints(ctx context.Context) (int, error) {
	dir, err := o.execCheckpointsDir()
	if err != nil {
		return 0, err
	}
	dirInfo, err := os.Lstat(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 0, nil
		}
		return 0, fmt.Errorf("launcher: stat checkpoint dir: %w", err)
	}
	if dirInfo.Mode()&os.ModeSymlink != 0 || !dirInfo.IsDir() {
		return 0, errors.New("launcher: checkpoint directory must not be a symlink")
	}
	unfinished, err := o.listDurableUnfinishedTaskIDs(ctx)
	if err != nil {
		return 0, err
	}

	// Snapshot protected task IDs (durable unfinished tasks + in-memory active/resumable task).
	keep := make(map[string]struct{}, len(unfinished)+4)
	for id := range unfinished {
		keep[id] = struct{}{}
	}
	o.mu.Lock()
	if o.activeExecJob != nil {
		if isSafeExecTaskID(o.lastExecTask.taskID) && o.lastExecTask.jobID == o.activeExecJob.jobID {
			keep[o.lastExecTask.taskID] = struct{}{}
		}
		if isSafeExecTaskID(o.activeExecJob.sourceResumeTaskID) {
			keep[o.activeExecJob.sourceResumeTaskID] = struct{}{}
		}
	}
	if o.lastExecTask.canResume {
		if isSafeExecTaskID(o.lastExecTask.resumableTaskID) {
			keep[o.lastExecTask.resumableTaskID] = struct{}{}
		}
		if isSafeExecTaskID(o.lastExecTask.taskID) {
			keep[o.lastExecTask.taskID] = struct{}{}
		}
	}
	o.mu.Unlock()

	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0, fmt.Errorf("launcher: read checkpoint dir: %w", err)
	}
	staleTaskIDs := make(map[string]struct{})
	for _, e := range entries {
		name := e.Name()
		var taskID string
		switch {
		case strings.HasSuffix(name, ".meta.json"):
			taskID = strings.TrimSuffix(name, ".meta.json")
		case strings.HasSuffix(name, ".json"):
			taskID = strings.TrimSuffix(name, ".json")
		default:
			continue
		}
		if !isSafeExecTaskID(taskID) {
			continue
		}
		if _, protected := keep[taskID]; protected {
			continue
		}
		staleTaskIDs[taskID] = struct{}{}
	}

	removed := 0
	var firstErr error
	for taskID := range staleTaskIDs {
		removedAny := false
		for _, suffix := range []string{".json", ".meta.json"} {
			fullPath := filepath.Join(dir, taskID+suffix)
			fi, lErr := os.Lstat(fullPath)
			if lErr != nil || fi.Mode()&os.ModeSymlink != 0 || !fi.Mode().IsRegular() {
				continue
			}
			if rmErr := os.Remove(fullPath); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
				if firstErr == nil {
					firstErr = fmt.Errorf("launcher: remove stale checkpoint: %w", rmErr)
				}
				continue
			}
			removedAny = true
		}
		if removedAny {
			removed++
		}
	}
	return removed, firstErr
}

// MCPConfigJSON returns a ready-to-paste Claude Desktop / Cursor MCP client config snippet
// WITHOUT silently attaching --accept-execution-consent (Codex P0-01: user must explicitly opt in
// after reviewing controlled execution permissions!).
func MCPConfigJSON(launcherExe string) (string, error) {
	return MCPConfigForHost(launcherExe, "default")
}

// MCPConfigForHost returns a zero-secret, ready-to-copy MCP configuration snippet for the requested
// host ("default"/"claude"/"cursor", "antigravity"/"agy", "codex", "opencode", or "all").
// None of the emitted snippets silently inject --accept-execution-consent.
func MCPConfigForHost(launcherExe, host string) (string, error) {
	if strings.TrimSpace(launcherExe) == "" {
		exe, err := os.Executable()
		if err != nil {
			launcherExe = "dive-launcher"
		} else {
			launcherExe = exe
		}
	}
	const consentNote = "Add \"--accept-execution-consent\" to args ONLY after reviewing controlled execution & OS approval requirements."
	mcpServersCfg := func() map[string]any {
		return map[string]any{
			"mcpServers": map[string]any{
				"divemakeup": map[string]any{
					"command": launcherExe,
					"args":    []string{"--mcp-stdio"},
				},
			},
		}
	}
	opencodeCfg := func() map[string]any {
		return map[string]any{
			"mcp": map[string]any{
				"divemakeup": map[string]any{
					"type":    "local",
					"command": []string{launcherExe, "--mcp-stdio"},
				},
			},
		}
	}
	codexTOML := func() string {
		return fmt.Sprintf(
			"# %s\n[mcp_servers.divemakeup]\ncommand = %s\nargs = [\"--mcp-stdio\"]\n",
			consentNote,
			strconv.Quote(launcherExe),
		)
	}

	switch strings.ToLower(strings.TrimSpace(host)) {
	case "", "default", "claude", "claude_desktop", "claude-desktop", "cursor", "antigravity", "agy":
		raw, err := json.MarshalIndent(mcpServersCfg(), "", "  ")
		if err != nil {
			return "", err
		}
		return string(raw) + "\n", nil
	case "codex":
		return codexTOML(), nil
	case "opencode":
		raw, err := json.MarshalIndent(opencodeCfg(), "", "  ")
		if err != nil {
			return "", err
		}
		return string(raw) + "\n", nil
	case "all":
		bundle := map[string]any{
			"antigravity":    mcpServersCfg(),
			"claude_desktop": mcpServersCfg(),
			"cursor":         mcpServersCfg(),
			"codex_toml":     codexTOML(),
			"opencode":       opencodeCfg(),
		}
		raw, err := json.MarshalIndent(bundle, "", "  ")
		if err != nil {
			return "", err
		}
		return string(raw) + "\n", nil
	default:
		return "", fmt.Errorf("launcher: unsupported --mcp-host %q (allowed: default, antigravity, agy, claude, cursor, codex, opencode, all)", host)
	}
}
