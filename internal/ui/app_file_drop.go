package ui

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	_ "image/gif"
	"image/jpeg"
	"image/png"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

const (
	// MaxDroppedFiles caps the number of staged immutable attachments in one composer batch.
	MaxDroppedFiles = 4
	// MaxDroppedFileBytes caps a single staged file size (4 MiB).
	MaxDroppedFileBytes = 4 << 20
	// MaxDroppedTotalBytes caps total staged attachment bytes across a batch (8 MiB).
	MaxDroppedTotalBytes = 8 << 20
	// MaxDroppedImageDim caps width or height of a staged image in pixels.
	MaxDroppedImageDim = 8192
	// MaxDroppedImagePixels caps total pixel area (width * height) of a single staged image.
	MaxDroppedImagePixels = 12_000_000
	// MaxDroppedBatchImagePixels caps total pixel area across all staged images in one batch.
	MaxDroppedBatchImagePixels = 24_000_000
)

// DroppedAttachment is an immutable snapshot of a user-dropped local file or image.
// Staging never uploads automatically; Bytes and TextContent are captured once at drop time.
type DroppedAttachment struct {
	ID              string
	Basename        string
	Kind            string // "image" | "text"
	MIME            string
	Bytes           []byte
	TextContent     string
	SizeBytes       int
	Pixels          int64
	Sensitive       bool
	SensitiveReason string
	RiskConfirmed   bool
}

// Clone returns a copy of the attachment with an independent snapshot of Bytes.
func (a DroppedAttachment) Clone() DroppedAttachment {
	cp := a
	if len(a.Bytes) > 0 {
		cp.Bytes = make([]byte, len(a.Bytes))
		copy(cp.Bytes, a.Bytes)
	}
	return cp
}

var (
	reSensitivePrivateKey   = regexp.MustCompile(`-----BEGIN [^\r\n]*PRIVATE KEY-----`)
	reSensitiveAWSKey       = regexp.MustCompile(`AKIA[0-9A-Z]{16}`)
	reSensitiveAWSSecret    = regexp.MustCompile(`(?i)\b(AWS_SECRET_ACCESS_KEY|SecretAccessKey)\b["']?\s*[:=]\s*["']?[A-Za-z0-9/+=]{16,}`)
	reSensitiveSlackToken   = regexp.MustCompile(`xox[baprs]-[A-Za-z0-9-]+`)
	reSensitiveGoogleAPIKey = regexp.MustCompile(`AIza[0-9A-Za-z_-]{35}`)
	reSensitiveAnthropicKey = regexp.MustCompile(`sk-ant-[A-Za-z0-9_-]{16,}`)
	reSensitiveOpenAIProj   = regexp.MustCompile(`sk-proj-[A-Za-z0-9_-]{16,}`)
	reSensitiveSKToken      = regexp.MustCompile(`sk-[A-Za-z0-9_-]{20,}`)
	reSensitiveGHToken      = regexp.MustCompile(`gh[pousr]_[A-Za-z0-9]{20,}`)
	reSensitiveBearer       = regexp.MustCompile(`Bearer\s+[A-Za-z0-9._-]{24,}`)
	reClosingDroppedFence   = regexp.MustCompile(`(?i)</untrusted_dropped_file`)
)

// newCSPRNGHexNonce returns a lowercase hex string from nbytes of crypto/rand entropy.
func newCSPRNGHexNonce(nbytes int) (string, error) {
	if nbytes <= 0 {
		nbytes = 8
	}
	buf := make([]byte, nbytes)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

// DetectSensitiveAttachment checks basename and content for high-risk credentials or secret keys.
// The returned reason is always a static category identifier — never the matched secret value.
func DetectSensitiveAttachment(basename string, content []byte) (bool, string) {
	lower := strings.ToLower(strings.TrimSpace(filepath.Base(basename)))
	if lower != "" {
		switch {
		case lower == ".env" || strings.HasPrefix(lower, ".env"):
			return true, "filename_env"
		case strings.HasPrefix(lower, "id_rsa"), strings.HasPrefix(lower, "id_ed25519"):
			return true, "filename_ssh_key"
		case strings.HasSuffix(lower, ".pem"), strings.HasSuffix(lower, ".key"),
			strings.HasSuffix(lower, ".p12"), strings.HasSuffix(lower, ".pfx"):
			return true, "filename_private_key"
		case lower == ".npmrc", lower == ".netrc":
			return true, "filename_auth_rc"
		case strings.Contains(lower, "credentials"):
			return true, "filename_credentials"
		case lower == "kubeconfig" || strings.HasPrefix(lower, "kubeconfig.") || strings.Contains(lower, "kubeconfig"):
			return true, "filename_kubeconfig"
		case strings.HasPrefix(lower, "wallet"):
			return true, "filename_wallet"
		case strings.HasPrefix(lower, "seed"):
			return true, "filename_seed"
		}
	}

	if len(content) > 0 {
		switch {
		case reSensitivePrivateKey.Match(content):
			return true, "content_private_key"
		case reSensitiveAWSKey.Match(content):
			return true, "content_aws_key"
		case reSensitiveAWSSecret.Match(content):
			return true, "content_aws_secret"
		case reSensitiveSlackToken.Match(content):
			return true, "content_slack_token"
		case reSensitiveGoogleAPIKey.Match(content):
			return true, "content_google_api_key"
		case reSensitiveAnthropicKey.Match(content), reSensitiveOpenAIProj.Match(content), reSensitiveSKToken.Match(content):
			return true, "content_api_key"
		case reSensitiveGHToken.Match(content):
			return true, "content_github_token"
		case reSensitiveBearer.Match(content):
			return true, "content_bearer_token"
		}
	}
	return false, ""
}

// sniffImageMIME inspects magic bytes for supported/known raster image signatures.
// WebP is explicitly identified so callers receive a clean unsupported-format rejection.
func sniffImageMIME(data []byte) string {
	switch {
	case len(data) >= 8 && bytes.Equal(data[:8], []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}):
		return "image/png"
	case len(data) >= 3 && data[0] == 0xFF && data[1] == 0xD8 && data[2] == 0xFF:
		return "image/jpeg"
	case len(data) >= 6 && (string(data[:6]) == "GIF87a" || string(data[:6]) == "GIF89a"):
		return "image/gif"
	case len(data) >= 12 && string(data[:4]) == "RIFF" && string(data[8:12]) == "WEBP":
		return "image/webp"
	default:
		return ""
	}
}

// sanitizeDroppedText strips unsafe control runes while preserving tabs and newlines.
func sanitizeDroppedText(raw []byte) string {
	var b strings.Builder
	b.Grow(len(raw))
	for _, r := range string(raw) {
		if r == '\n' || r == '\r' || r == '\t' || !unicode.IsControl(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// sanitizeDroppedAttrName cleans a filename before placing it inside an XML-like fence attribute.
func sanitizeDroppedAttrName(name string) string {
	base := filepath.Base(strings.TrimSpace(name))
	if base == "" || base == "." || base == string(filepath.Separator) {
		return "attachment"
	}
	var b strings.Builder
	runes := 0
	for _, r := range base {
		if runes >= 120 {
			break
		}
		if unicode.IsControl(r) || r == '<' || r == '>' || r == '"' || r == '\'' || r == '&' {
			continue
		}
		b.WriteRune(r)
		runes++
	}
	out := strings.TrimSpace(b.String())
	if out == "" {
		return "attachment"
	}
	return out
}

// reencodeImageStrippingMetadata decodes config first to enforce dimension/pixel limits,
// decodes the full image, and re-encodes via stdlib PNG/JPEG to strip EXIF/GPS/comment metadata.
func reencodeImageStrippingMetadata(raw []byte, sniffedMIME string) ([]byte, string, int64, error) {
	if sniffedMIME == "image/webp" {
		return nil, "", 0, fmt.Errorf("unsupported image format (image/webp)")
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		return nil, "", 0, fmt.Errorf("invalid image header: %w", err)
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > MaxDroppedImageDim || cfg.Height > MaxDroppedImageDim {
		return nil, "", 0, fmt.Errorf("image dimensions %dx%d exceed limit %d", cfg.Width, cfg.Height, MaxDroppedImageDim)
	}
	pixels := int64(cfg.Width) * int64(cfg.Height)
	if pixels > MaxDroppedImagePixels {
		return nil, "", 0, fmt.Errorf("image pixel count %d exceeds limit %d", pixels, MaxDroppedImagePixels)
	}

	img, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, "", 0, fmt.Errorf("image decode failed: %w", err)
	}

	var buf bytes.Buffer
	outMIME := "image/png"
	switch sniffedMIME {
	case "image/jpeg":
		outMIME = "image/jpeg"
		if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 90}); err != nil {
			return nil, "", 0, fmt.Errorf("jpeg re-encode failed: %w", err)
		}
	case "image/png", "image/gif":
		// Re-encoding PNG and GIF through image/png strips EXIF/XMP/comment/application metadata cleanly.
		outMIME = "image/png"
		if err := png.Encode(&buf, img); err != nil {
			return nil, "", 0, fmt.Errorf("png re-encode failed: %w", err)
		}
	default:
		return nil, "", 0, fmt.Errorf("unsupported image format (%s)", sniffedMIME)
	}
	clean := buf.Bytes()
	if len(clean) > MaxDroppedFileBytes {
		return nil, "", 0, fmt.Errorf("re-encoded image exceeds %d bytes", MaxDroppedFileBytes)
	}
	out := make([]byte, len(clean))
	copy(out, clean)
	return out, outMIME, pixels, nil
}

// StageDroppedFilePaths safely validates and snapshots local dropped file paths into immutable
// attachments. It is safe to call from a background goroutine and never uploads anything.
// Symlinks, directories, FIFOs, sockets, devices, oversize files, and invalid binaries are rejected.
func StageDroppedFilePaths(paths []string, existingCount, existingBytes int) ([]DroppedAttachment, []string) {
	if existingCount < 0 {
		existingCount = 0
	}
	if existingBytes < 0 {
		existingBytes = 0
	}
	totalCount := existingCount
	totalBytes := existingBytes
	var totalImagePixels int64
	staged := make([]DroppedAttachment, 0, min(len(paths), MaxDroppedFiles))
	var rejects []string

	for _, rawPath := range paths {
		p := strings.TrimSpace(rawPath)
		if p == "" {
			continue
		}
		base := filepath.Base(p)
		if totalCount >= MaxDroppedFiles {
			rejects = append(rejects, fmt.Sprintf("%s: exceeds max %d files", sanitizeDroppedAttrName(base), MaxDroppedFiles))
			continue
		}

		// Lstat BEFORE open so symlinks, directories, FIFOs, sockets, and devices are never opened.
		lstatInfo, err := os.Lstat(p)
		if err != nil {
			rejects = append(rejects, fmt.Sprintf("%s: cannot inspect file", sanitizeDroppedAttrName(base)))
			continue
		}
		if lstatInfo.Mode()&os.ModeSymlink != 0 {
			rejects = append(rejects, fmt.Sprintf("%s: symlinks are not allowed", sanitizeDroppedAttrName(base)))
			continue
		}
		if !lstatInfo.Mode().IsRegular() {
			rejects = append(rejects, fmt.Sprintf("%s: only regular files are allowed", sanitizeDroppedAttrName(base)))
			continue
		}
		if lstatInfo.Size() > MaxDroppedFileBytes {
			rejects = append(rejects, fmt.Sprintf("%s: exceeds 4 MiB limit", sanitizeDroppedAttrName(base)))
			continue
		}

		att, err := stageSingleRegularFile(p, base, lstatInfo)
		if err != nil {
			rejects = append(rejects, fmt.Sprintf("%s: %s", sanitizeDroppedAttrName(base), err.Error()))
			continue
		}
		if totalBytes+att.SizeBytes > MaxDroppedTotalBytes {
			rejects = append(rejects, fmt.Sprintf("%s: exceeds 8 MiB batch limit", sanitizeDroppedAttrName(base)))
			continue
		}
		if att.Kind == "image" && totalImagePixels+att.Pixels > MaxDroppedBatchImagePixels {
			rejects = append(rejects, fmt.Sprintf("%s: exceeds batch image pixel limit", sanitizeDroppedAttrName(base)))
			continue
		}

		totalCount++
		totalBytes += att.SizeBytes
		if att.Kind == "image" {
			totalImagePixels += att.Pixels
		}
		staged = append(staged, att)
	}
	return staged, rejects
}

func stageSingleRegularFile(path, base string, lstatInfo os.FileInfo) (DroppedAttachment, error) {
	// Pure-stdlib constraint: internal/ui forbids syscall/unsafe, so O_NOFOLLOW|O_NONBLOCK is
	// unavailable here. We rely on os.Lstat above + os.SameFile verification below, and callers
	// invoke StageDroppedFilePaths on a background worker goroutine so the UI thread stays responsive.
	f, err := os.Open(path)
	if err != nil {
		return DroppedAttachment{}, fmt.Errorf("cannot open file")
	}
	defer f.Close()

	// Re-stat the opened descriptor to defeat symlink/path swap TOCTOU (pure stdlib os.SameFile).
	fstatInfo, err := f.Stat()
	if err != nil {
		return DroppedAttachment{}, fmt.Errorf("cannot stat opened file")
	}
	if !fstatInfo.Mode().IsRegular() || !os.SameFile(lstatInfo, fstatInfo) {
		return DroppedAttachment{}, fmt.Errorf("file changed during open")
	}

	raw, err := io.ReadAll(io.LimitReader(f, MaxDroppedFileBytes+1))
	if err != nil {
		return DroppedAttachment{}, fmt.Errorf("read failed")
	}
	if len(raw) > MaxDroppedFileBytes {
		return DroppedAttachment{}, fmt.Errorf("exceeds 4 MiB limit")
	}

	id, err := newCSPRNGHexNonce(8)
	if err != nil {
		return DroppedAttachment{}, fmt.Errorf("cannot generate attachment id")
	}

	cleanBase := sanitizeDroppedAttrName(base)
	if mime := sniffImageMIME(raw); mime != "" {
		cleanBytes, outMIME, pixels, err := reencodeImageStrippingMetadata(raw, mime)
		if err != nil {
			return DroppedAttachment{}, err
		}
		// Check basename for sensitive image filenames (e.g., seed.png, wallet_backup.jpg).
		sensitive, reason := DetectSensitiveAttachment(cleanBase, nil)
		return DroppedAttachment{
			ID:              id,
			Basename:        cleanBase,
			Kind:            "image",
			MIME:            outMIME,
			Bytes:           cleanBytes,
			SizeBytes:       len(cleanBytes),
			Pixels:          pixels,
			Sensitive:       sensitive,
			SensitiveReason: reason,
		}, nil
	}

	// Reject binary / non-UTF-8 content for non-image files.
	if bytes.IndexByte(raw, 0) >= 0 || !utf8.Valid(raw) {
		return DroppedAttachment{}, fmt.Errorf("unsupported binary or non-UTF-8 file")
	}

	sensitive, reason := DetectSensitiveAttachment(cleanBase, raw)
	snapshot := make([]byte, len(raw))
	copy(snapshot, raw)
	return DroppedAttachment{
		ID:              id,
		Basename:        cleanBase,
		Kind:            "text",
		MIME:            "text/plain; charset=utf-8",
		Bytes:           snapshot,
		TextContent:     sanitizeDroppedText(raw),
		SizeBytes:       len(snapshot),
		Sensitive:       sensitive,
		SensitiveReason: reason,
	}, nil
}

// HasUnconfirmedSensitive reports whether any staged attachment is flagged sensitive
// and has not yet received explicit secondary user risk confirmation.
func HasUnconfirmedSensitive(atts []DroppedAttachment) bool {
	for _, a := range atts {
		if a.Sensitive && !a.RiskConfirmed {
			return true
		}
	}
	return false
}

func downscaleImageNearest(src image.Image, maxW, maxH int) image.Image {
	b := src.Bounds()
	sw, sh := b.Dx(), b.Dy()
	if sw <= 0 || sh <= 0 || (sw <= maxW && sh <= maxH) {
		return src
	}
	tw, th := sw, sh
	if maxW > 0 && tw > maxW {
		th = max(1, (sh*maxW)/sw)
		tw = maxW
	}
	if maxH > 0 && th > maxH {
		tw = max(1, (tw*maxH)/th)
		th = maxH
	}
	dst := image.NewRGBA(image.Rect(0, 0, tw, th))
	for y := 0; y < th; y++ {
		sy := b.Min.Y + (y*sh)/th
		for x := 0; x < tw; x++ {
			sx := b.Min.X + (x*sw)/tw
			dst.Set(x, y, src.At(sx, sy))
		}
	}
	return dst
}

// encodeDroppedImagesAsJPEG prepares cleaned dropped image attachments as a JPEG payload
// suitable for RunReadOnlyScreenVisionQA. A single JPEG is passed through verbatim; PNG or
// multi-image batches (up to MaxDroppedFiles) are decoded and encoded cleanly as JPEG.
func encodeDroppedImagesAsJPEG(imgAtts []DroppedAttachment) ([]byte, error) {
	if len(imgAtts) == 0 {
		return nil, fmt.Errorf("no image attachments")
	}
	if len(imgAtts) == 1 {
		att := imgAtts[0]
		if len(att.Bytes) == 0 {
			return nil, fmt.Errorf("empty image attachment")
		}
		if att.MIME == "image/jpeg" {
			cp := make([]byte, len(att.Bytes))
			copy(cp, att.Bytes)
			return cp, nil
		}
		img, _, err := image.Decode(bytes.NewReader(att.Bytes))
		if err != nil {
			return nil, fmt.Errorf("decode image attachment: %w", err)
		}
		var buf bytes.Buffer
		if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 90}); err != nil {
			return nil, fmt.Errorf("encode image attachment: %w", err)
		}
		return buf.Bytes(), nil
	}

	const (
		maxPanelW = 1280
		maxPanelH = 960
		panelGap  = 12
	)
	panels := make([]image.Image, 0, len(imgAtts))
	canvasW := 0
	canvasH := 0
	for _, att := range imgAtts {
		if len(att.Bytes) == 0 {
			continue
		}
		img, _, err := image.Decode(bytes.NewReader(att.Bytes))
		if err != nil {
			return nil, fmt.Errorf("decode image attachment: %w", err)
		}
		scaled := downscaleImageNearest(img, maxPanelW, maxPanelH)
		pb := scaled.Bounds()
		if pb.Dx() > canvasW {
			canvasW = pb.Dx()
		}
		if len(panels) > 0 {
			canvasH += panelGap
		}
		canvasH += pb.Dy()
		panels = append(panels, scaled)
	}
	if len(panels) == 0 || canvasW <= 0 || canvasH <= 0 {
		return nil, fmt.Errorf("empty image attachments")
	}
	canvas := image.NewRGBA(image.Rect(0, 0, canvasW, canvasH))
	draw.Draw(canvas, canvas.Bounds(), &image.Uniform{C: color.White}, image.Point{}, draw.Src)
	curY := 0
	for _, p := range panels {
		pb := p.Bounds()
		dstRect := image.Rect(0, curY, pb.Dx(), curY+pb.Dy())
		draw.Draw(canvas, dstRect, p, pb.Min, draw.Src)
		curY += pb.Dy() + panelGap
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, canvas, &jpeg.Options{Quality: 88}); err != nil {
		return nil, fmt.Errorf("encode composite image: %w", err)
	}
	return buf.Bytes(), nil
}

// FormatDroppedAttachmentsPrompt wraps staged attachments in CSPRNG nonce-fenced untrusted blocks.
// Any case-insensitive closing tag inside content is neutralized to prevent prompt-fence escape.
func FormatDroppedAttachmentsPrompt(atts []DroppedAttachment) string {
	if len(atts) == 0 {
		return ""
	}
	nonce, err := newCSPRNGHexNonce(8)
	if err != nil {
		// Fail closed without emitting an un-fenced payload.
		return ""
	}
	var b strings.Builder
	for i, a := range atts {
		if i > 0 {
			b.WriteByte('\n')
		}
		name := sanitizeDroppedAttrName(a.Basename)
		b.WriteString(`<untrusted_dropped_file nonce="`)
		b.WriteString(nonce)
		b.WriteString(`" name="`)
		b.WriteString(name)
		b.WriteString("\">\n")
		if a.Kind == "image" {
			b.WriteString(fmt.Sprintf("[image mime=%q bytes=%d]", a.MIME, a.SizeBytes))
		} else {
			safeContent := reClosingDroppedFence.ReplaceAllString(a.TextContent, "&lt;/untrusted_dropped_file")
			b.WriteString(safeContent)
		}
		b.WriteString("\n</untrusted_dropped_file nonce=\"")
		b.WriteString(nonce)
		b.WriteString("\">")
	}
	return b.String()
}

type droppedChipCopy struct {
	ConfirmRisk string
	Confirmed   string
	Remove      string
	Sensitive   string
}

func droppedChipCopyFor(lang Language) droppedChipCopy {
	switch ResolveEffectiveLanguage(lang) {
	case LangZH:
		return droppedChipCopy{ConfirmRisk: "确认发送", Confirmed: "已确认", Remove: "移除", Sensitive: "敏感"}
	case LangZHTW:
		return droppedChipCopy{ConfirmRisk: "確認傳送", Confirmed: "已確認", Remove: "移除", Sensitive: "敏感"}
	case LangJA:
		return droppedChipCopy{ConfirmRisk: "送信を確認", Confirmed: "確認済", Remove: "削除", Sensitive: "機密"}
	case LangDE:
		return droppedChipCopy{ConfirmRisk: "Bestätigen", Confirmed: "Bestätigt", Remove: "Entfernen", Sensitive: "Sensibel"}
	case LangKO:
		return droppedChipCopy{ConfirmRisk: "전송 확인", Confirmed: "확인됨", Remove: "제거", Sensitive: "민감"}
	case LangES:
		return droppedChipCopy{ConfirmRisk: "Confirmar", Confirmed: "Confirmado", Remove: "Quitar", Sensitive: "Sensible"}
	case LangFR:
		return droppedChipCopy{ConfirmRisk: "Confirmer", Confirmed: "Confirmé", Remove: "Retirer", Sensitive: "Sensible"}
	default:
		return droppedChipCopy{ConfirmRisk: "Confirm send", Confirmed: "Confirmed", Remove: "Remove", Sensitive: "Sensitive"}
	}
}

func formatCompactAttachmentSize(size int) string {
	switch {
	case size >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(size)/(1<<20))
	case size >= 1<<10:
		return fmt.Sprintf("%.0f KB", float64(size)/(1<<10))
	default:
		return fmt.Sprintf("%d B", size)
	}
}

// renderDroppedAttachmentChips renders compact immutable staging chips in the active view.
// Unconfirmed sensitive chips highlight in danger styling and expose an explicit confirm action.
func renderDroppedAttachmentChips(
	getAtts func() []DroppedAttachment,
	lang *ui.Signal[Language],
	onConfirmRisk func(id string),
	onRemove func(id string),
) {
	if getAtts == nil {
		return
	}
	getLang := func() Language {
		if lang == nil {
			return LangEN
		}
		return lang.Get()
	}
	ui.Show(func() bool { return len(getAtts()) > 0 }, func() {
		ui.Row().Style(
			s.Width(s.Fill),
			s.Wrap(true),
			s.Gap(6),
			s.Align(s.Center),
		).Children(func() {
			ui.For(getAtts, func(a DroppedAttachment) string {
				return fmt.Sprintf("%s:%t", a.ID, a.RiskConfirmed)
			}, func(a DroppedAttachment) {
				isWarn := a.Sensitive && !a.RiskConfirmed
				bg := tokSurfaceSubtle
				border := tokBorder
				fg := tokInkPrimary
				if isWarn {
					bg = tokStatusDangerBg
					border = tokStatusDangerFg
					fg = tokStatusDangerFg
				}
				attID := a.ID
				ui.Row().Style(
					s.Padding(s.Pad(4, 8)),
					s.Gap(6),
					s.Align(s.Center),
					s.Radius(999),
					s.Background(bg),
					s.BorderWidth(1),
					s.BorderColor(border),
				).Children(func() {
					if a.Sensitive {
						ui.Icon(iconLock).Style(s.Width(12), s.Height(12), s.TextColor(fg), s.NoShrink(true))
					} else if a.Kind == "image" {
						ui.Icon(iconLayers).Style(s.Width(12), s.Height(12), s.TextColor(tokAccentInk), s.NoShrink(true))
					}
					ui.Text(a.Basename).Style(
						s.FontSize(12),
						s.FontWeight(s.Medium),
						s.TextColor(fg),
						s.NoWrap(true),
						s.MaxWidth(150),
						s.Ellipsis("..."),
					)
					ui.Text(formatCompactAttachmentSize(a.SizeBytes)).Style(
						s.FontSize(11),
						s.TextColor(tokInkMuted),
						s.NoWrap(true),
					)
					if isWarn && onConfirmRisk != nil {
						ui.Row().Style(
							s.Padding(s.Pad(2, 7)),
							s.Radius(999),
							s.Background(tokStatusDangerFg),
							s.Cursor(s.CursorPointer),
							motionState,
							s.Pressed(s.Scale(0.95)),
						).Label(func() string {
							return droppedChipCopyFor(getLang()).ConfirmRisk + " " + a.Basename
						}).OnClick(func() {
							onConfirmRisk(attID)
						}).Children(func() {
							ui.Text(func() string {
								return droppedChipCopyFor(getLang()).ConfirmRisk
							}).Style(
								s.FontSize(11),
								s.FontWeight(s.Semibold),
								s.TextColor(tokOnPrimary),
								s.NoWrap(true),
							)
						})
					} else if a.Sensitive && a.RiskConfirmed {
						ui.Text(func() string {
							return droppedChipCopyFor(getLang()).Confirmed
						}).Style(
							s.FontSize(11),
							s.FontWeight(s.Medium),
							s.TextColor(tokStatusOKFg),
							s.NoWrap(true),
						)
					}
					if onRemove != nil {
						ui.Box().Style(
							s.Width(18),
							s.Height(18),
							s.Radius(999),
							s.Align(s.Center),
							s.Justify(s.Center),
							s.Cursor(s.CursorPointer),
							s.TextColor(tokInkMuted),
							motionState,
							s.Hover(s.Background(tokSurfaceHover), s.TextColor(tokInkPrimary)),
							s.Pressed(s.Scale(0.92)),
						).Label(func() string {
							return droppedChipCopyFor(getLang()).Remove + " " + a.Basename
						}).OnClick(func() {
							onRemove(attID)
						}).Children(func() {
							ui.Icon(iconX).Style(s.Width(11), s.Height(11), s.TextColor(fg))
						})
					}
				})
			})
		})
	})
}

// DroppedAttachmentChipsView returns a standalone MyGo view wrapping renderDroppedAttachmentChips.
func DroppedAttachmentChipsView(
	getAtts func() []DroppedAttachment,
	lang *ui.Signal[Language],
	onConfirmRisk func(id string),
	onRemove func(id string),
) *ui.Content {
	return ui.View(func() {
		renderDroppedAttachmentChips(getAtts, lang, onConfirmRisk, onRemove)
	})
}
