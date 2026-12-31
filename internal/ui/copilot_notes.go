package ui

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/web-casa/divemakeup/internal/buildflags"
	"github.com/web-casa/divemakeup/internal/config"
	"github.com/web-casa/divemakeup/internal/notes"
)

const (
	// DefaultCopilotSummaryInterval is the default accumulated-speech interval (within 60s-90s)
	// before triggering a periodic rolling summary.
	DefaultCopilotSummaryInterval = 75 * time.Second
	// MinCopilotSummaryInterval is the lower bound for periodic summary intervals.
	MinCopilotSummaryInterval = 60 * time.Second
	// MaxCopilotSummaryInterval is the upper bound for periodic summary intervals.
	MaxCopilotSummaryInterval = 90 * time.Second
	// DefaultCopilotMaxTranscriptEntries bounds the in-memory rolling transcript ring/slice.
	DefaultCopilotMaxTranscriptEntries = 200
)

var (
	// ErrCopilotSensitivePaused indicates outbound summarization was blocked because a sensitive
	// surface (e.g., terminal protection, sensitive app, or secure input) is active.
	ErrCopilotSensitivePaused = errors.New("copilot notes: outbound summarization paused on sensitive surface")
	// ErrCopilotNoSummarizer indicates RequestSummary was invoked without a configured summary callback.
	ErrCopilotNoSummarizer = errors.New("copilot notes: summarizer is not configured")
	// ErrCopilotRepoUnavailable indicates persistence was requested without a configured data directory.
	ErrCopilotRepoUnavailable = errors.New("copilot notes: repository is unavailable")
)

type v0120LocaleEntry struct {
	zh, tw, en, ja, de, ko, es, fr string
}

func (e v0120LocaleEntry) pick(lang Language) string {
	switch lang {
	case LangZH:
		return e.zh
	case LangZHTW:
		return e.tw
	case LangEN:
		return e.en
	case LangJA:
		return e.ja
	case LangDE:
		return e.de
	case LangKO:
		return e.ko
	case LangES:
		return e.es
	case LangFR:
		return e.fr
	default:
		return e.en
	}
}

// v0120FallbackDict provides full 8-locale copy for Copilot Notes and the meeting_notes
// cleanup row until the main i18n dictionary pass merges these keys into i18n*.go.
var v0120FallbackDict = map[string]v0120LocaleEntry{
	"data_clear_notes_title": {
		zh: "会议纪要与转写记录",
		tw: "會議紀要與轉寫紀錄",
		en: "Meeting Notes & Transcripts",
		ja: "会議メモと文字起こし履歴",
		de: "Besprechungsnotizen & Transkripte",
		ko: "회의록 및 전사 기록",
		es: "Notas de reunión y transcripciones",
		fr: "Notes de réunion et transcriptions",
	},
	"data_clear_notes_desc": {
		zh: "删除本地保存的会议纪要 Markdown 文件；不影响 API 密钥、任务历史或偏好设置。",
		tw: "刪除本機儲存的會議紀要 Markdown 檔案；不影響 API 金鑰、任務歷史或偏好設定。",
		en: "Deletes locally saved meeting note Markdown files; keeps API keys, task history, and preferences.",
		ja: "ローカルに保存された会議メモの Markdown ファイルを削除します。API キーや設定は保持されます。",
		de: "Löscht lokal gespeicherte Markdown-Besprechungsnotizen; API-Schlüssel und Einstellungen bleiben erhalten.",
		ko: "로컬에 저장된 회의록 Markdown 파일을 삭제합니다. API 키와 설정은 유지됩니다.",
		es: "Elimina los archivos Markdown de notas locales; conserva claves de API y preferencias.",
		fr: "Supprime les fichiers Markdown de notes locales ; conserve les clés API et préférences.",
	},
	"copilot_notes_title": {
		zh: "随行纪要",
		tw: "隨行紀要",
		en: "Copilot Notes",
		ja: "コパイロットメモ",
		de: "Copilot-Notizen",
		ko: "코파일럿 노트",
		es: "Notas de Copilot",
		fr: "Notes Copilot",
	},
	"copilot_notes_subtitle": {
		zh: "滚动转写时间轴、定期要点总结与待办清单，仅保存在本机 Markdown 文件中。",
		tw: "捲動轉寫時間軸、定期重點總結與待辦清單，僅儲存在本機 Markdown 檔案中。",
		en: "Rolling timestamped transcript, periodic summaries, and action items saved as local Markdown.",
		ja: "タイムスタンプ付きの文字起こし、定期要約、To-Do をローカル Markdown に保存します。",
		de: "Fortlaufendes Transkript mit Zeitstempeln, Zusammenfassungen und Aufgaben als lokales Markdown.",
		ko: "타임스탬프 전사, 주기적 요약, 할 일 목록을 로컬 Markdown으로 저장합니다.",
		es: "Transcripción con marcas de tiempo, resúmenes periódicos y tareas guardadas en Markdown local.",
		fr: "Transcription horodatée, résumés périodiques et tâches enregistrés en Markdown local.",
	},
	"copilot_source_mic_only_store": {
		zh: "仅麦克风（商店版）",
		tw: "僅麥克風（商店版）",
		en: "Microphone Only (Store Build)",
		ja: "マイクのみ（ストア版）",
		de: "Nur Mikrofon (Store-Version)",
		ko: "마이크 전용 (스토어 버전)",
		es: "Solo micrófono (versión Store)",
		fr: "Microphone uniquement (version Store)",
	},
	"copilot_source_dual_mix": {
		zh: "麦克风 + 系统音频混音",
		tw: "麥克風 + 系統音訊混音",
		en: "Mic + System Audio Mix",
		ja: "マイク + システム音声ミックス",
		de: "Mikrofon + Systemaudio-Mix",
		ko: "마이크 + 시스템 오디오 믹스",
		es: "Mezcla de micrófono + audio del sistema",
		fr: "Mix microphone + audio système",
	},
	"copilot_source_mic_only_direct": {
		zh: "仅麦克风（系统音频未开启）",
		tw: "僅麥克風（系統音訊未開啟）",
		en: "Microphone Only (System Audio Off)",
		ja: "マイクのみ（システム音声オフ）",
		de: "Nur Mikrofon (Systemaudio aus)",
		ko: "마이크 전용 (시스템 오디오 꺼짐)",
		es: "Solo micrófono (audio del sistema apagado)",
		fr: "Microphone uniquement (audio système coupé)",
	},
	"copilot_status_idle": {
		zh: "待机中",
		tw: "待機中",
		en: "Idle",
		ja: "待機中",
		de: "Bereit",
		ko: "대기 중",
		es: "Inactivo",
		fr: "Inactif",
	},
	"copilot_status_recording": {
		zh: "记录中",
		tw: "記錄中",
		en: "Recording",
		ja: "記録中",
		de: "Aufnahme läuft",
		ko: "기록 중",
		es: "Grabando",
		fr: "Enregistrement",
	},
	"copilot_status_paused": {
		zh: "已暂停（保留历史文件）",
		tw: "已暫停（保留歷史檔案）",
		en: "Paused (history kept)",
		ja: "一時停止（履歴保持）",
		de: "Pausiert (Verlauf bleibt)",
		ko: "일시 중지됨 (기록 유지)",
		es: "En pausa (historial conservado)",
		fr: "En pause (historique conservé)",
	},
	"copilot_status_sensitive_paused": {
		zh: "隐私保护已暂停总结",
		tw: "隱私保護已暫停總結",
		en: "Summary paused for privacy",
		ja: "プライバシー保護のため要約停止中",
		de: "Zusammenfassung aus Datenschutzgründen pausiert",
		ko: "개인정보 보호로 요약 일시 중지됨",
		es: "Resumen en pausa por privacidad",
		fr: "Résumé en pause pour confidentialité",
	},
	"copilot_btn_start": {
		zh: "开始记录",
		tw: "開始記錄",
		en: "Start Notes",
		ja: "記録を開始",
		de: "Starten",
		ko: "기록 시작",
		es: "Iniciar",
		fr: "Démarrer",
	},
	"copilot_btn_pause": {
		zh: "暂停记录",
		tw: "暫停記錄",
		en: "Pause Recording",
		ja: "記録を一時停止",
		de: "Aufnahme pausieren",
		ko: "기록 일시 중지",
		es: "Pausar grabación",
		fr: "Mettre en pause",
	},
	"copilot_btn_resume": {
		zh: "继续记录",
		tw: "繼續記錄",
		en: "Resume Recording",
		ja: "記録を再開",
		de: "Aufnahme fortsetzen",
		ko: "기록 재개",
		es: "Reanudar grabación",
		fr: "Reprendre",
	},
	"copilot_btn_summarize": {
		zh: "立即总结",
		tw: "立即總結",
		en: "Summarize Now",
		ja: "今すぐ要約",
		de: "Jetzt zusammenfassen",
		ko: "지금 요약",
		es: "Resumir ahora",
		fr: "Résumer maintenant",
	},
	"copilot_btn_save": {
		zh: "保存纪要",
		tw: "儲存紀要",
		en: "Save Note",
		ja: "メモを保存",
		de: "Notiz speichern",
		ko: "노트 저장",
		es: "Guardar nota",
		fr: "Enregistrer",
	},
	"copilot_btn_copy_md": {
		zh: "复制 Markdown",
		tw: "複製 Markdown",
		en: "Copy Markdown",
		ja: "Markdown をコピー",
		de: "Markdown kopieren",
		ko: "Markdown 복사",
		es: "Copiar Markdown",
		fr: "Copier Markdown",
	},
	"copilot_btn_copied": {
		zh: "已复制",
		tw: "已複製",
		en: "Copied",
		ja: "コピー済み",
		de: "Kopiert",
		ko: "복사됨",
		es: "Copiado",
		fr: "Copié",
	},
	"copilot_btn_clear_history": {
		zh: "清空历史记录",
		tw: "清空歷史紀錄",
		en: "Clear History",
		ja: "履歴を消去",
		de: "Verlauf löschen",
		ko: "기록 지우기",
		es: "Borrar historial",
		fr: "Effacer l'historique",
	},
	"copilot_btn_confirm_clear": {
		zh: "确认清空历史？",
		tw: "確認清空歷史？",
		en: "Confirm Clear?",
		ja: "消去しますか？",
		de: "Wirklich löschen?",
		ko: "지울까요?",
		es: "¿Confirmar?",
		fr: "Confirmer ?",
	},
	"copilot_btn_cancel": {
		zh: "取消",
		tw: "取消",
		en: "Cancel",
		ja: "キャンセル",
		de: "Abbrechen",
		ko: "취소",
		es: "Cancelar",
		fr: "Annuler",
	},
	"copilot_section_key_points": {
		zh: "核心要点",
		tw: "核心要點",
		en: "Key Points",
		ja: "主な要点",
		de: "Kernpunkte",
		ko: "핵심 요약",
		es: "Puntos clave",
		fr: "Points clés",
	},
	"copilot_section_todos": {
		zh: "待办事项",
		tw: "待辦事項",
		en: "To-Do",
		ja: "To-Do",
		de: "Aufgaben",
		ko: "할 일",
		es: "Pendientes",
		fr: "À faire",
	},
	"copilot_section_transcript": {
		zh: "滚动转写",
		tw: "捲動轉寫",
		en: "Transcript",
		ja: "文字起こし",
		de: "Transkript",
		ko: "전사 타임라인",
		es: "Transcripción",
		fr: "Transcription",
	},
	"copilot_section_history": {
		zh: "历史纪要",
		tw: "歷史紀要",
		en: "Saved History",
		ja: "保存済み履歴",
		de: "Gespeicherter Verlauf",
		ko: "저장된 기록",
		es: "Historial guardado",
		fr: "Historique enregistré",
	},
	"copilot_empty_transcript": {
		zh: "暂无转写内容。",
		tw: "尚無轉寫內容。",
		en: "No transcript entries yet.",
		ja: "文字起こしはまだありません。",
		de: "Noch keine Transkripteinträge.",
		ko: "아직 전사 내용이 없습니다.",
		es: "Aún no hay transcripciones.",
		fr: "Aucune transcription pour le moment.",
	},
	"copilot_empty_summary": {
		zh: "暂无要点总结，点击「立即总结」或等待定期汇总。",
		tw: "尚無要點總結，點擊「立即總結」或等待定期彙整。",
		en: "No summary yet. Tap Summarize Now or wait for periodic summary.",
		ja: "要約はまだありません。「今すぐ要約」を押すか定期要約をお待ちください。",
		de: "Noch keine Zusammenfassung. Auf „Jetzt zusammenfassen“ tippen oder warten.",
		ko: "요약이 아직 없습니다. ‘지금 요약’을 누르거나 주기적 요약을 기다리세요.",
		es: "Aún no hay resumen. Pulsa Resumir ahora o espera el resumen periódico.",
		fr: "Aucun résumé. Cliquez sur Résumer maintenant ou patientez.",
	},
	"copilot_empty_todos": {
		zh: "暂无待办事项。",
		tw: "尚無待辦事項。",
		en: "No action items yet.",
		ja: "To-Do はまだありません。",
		de: "Noch keine Aufgaben.",
		ko: "아직 할 일이 없습니다.",
		es: "Aún no hay tareas.",
		fr: "Aucune tâche pour le moment.",
	},
	"copilot_empty_history": {
		zh: "暂无已保存的历史纪要。",
		tw: "尚無已儲存的歷史紀要。",
		en: "No saved meeting notes yet.",
		ja: "保存されたメモはまだありません。",
		de: "Noch keine gespeicherten Notizen.",
		ko: "저장된 회의록이 없습니다.",
		es: "Aún no hay notas guardadas.",
		fr: "Aucune note enregistrée.",
	},
	"copilot_sensitive_banner": {
		zh: "检测到敏感窗口或安全输入，已立即暂停向外发送总结请求。",
		tw: "偵測到敏感視窗或安全輸入，已立即暫停向外發送總結請求。",
		en: "Sensitive surface or secure input active — outbound summarization is paused.",
		ja: "機密画面またはセキュア入力を検知したため、外部要約を一時停止しました。",
		de: "Sensible Oberfläche oder sichere Eingabe aktiv — Zusammenfassung wurde pausiert.",
		ko: "민감한 화면 또는 보안 입력이 감지되어 외부 요약 전송이 일시 중지되었습니다.",
		es: "Superficie sensible o entrada segura activa: se pausó el resumen externo.",
		fr: "Surface sensible ou saisie sécurisée active : le résumé externe est en pause.",
	},
	"copilot_save_success": {
		zh: "已保存纪要。",
		tw: "已儲存紀要。",
		en: "Note saved.",
		ja: "メモを保存しました。",
		de: "Notiz gespeichert.",
		ko: "노트가 저장되었습니다.",
		es: "Nota guardada.",
		fr: "Note enregistrée.",
	},
	"copilot_clear_success_fmt": {
		zh: "已清空 %d 份历史纪要。",
		tw: "已清空 %d 份歷史紀要。",
		en: "Cleared %d saved notes.",
		ja: "%d 件の履歴メモを消去しました。",
		de: "%d gespeicherte Notizen gelöscht.",
		ko: "저장된 기록 %d개를 지웠습니다.",
		es: "Se borraron %d notas guardadas.",
		fr: "%d notes enregistrées effacées.",
	},
	"copilot_default_title": {
		zh: "会议纪要",
		tw: "會議紀要",
		en: "Meeting Note",
		ja: "会議メモ",
		de: "Besprechungsnotiz",
		ko: "회의록",
		es: "Nota de reunión",
		fr: "Note de réunion",
	},
	"copilot_pause_keeps_history_hint": {
		zh: "暂停仅停止当前记录，不会删除任何已保存的历史纪要。",
		tw: "暫停僅停止目前記錄，不會刪除任何已儲存的歷史紀要。",
		en: "Pausing only halts recording and never deletes saved history files.",
		ja: "一時停止は記録を止めるだけで、保存済みの履歴ファイルは削除されません。",
		de: "Pausieren stoppt nur die Aufnahme und löscht niemals gespeicherte Dateien.",
		ko: "일시 중지는 현재 기록만 멈추며 저장된 파일은 삭제하지 않습니다.",
		es: "Pausar solo detiene la grabación y nunca borra los archivos guardados.",
		fr: "Mettre en pause arrête uniquement la capture sans supprimer l'historique.",
	},
	"copilot_auto_summary_hint_fmt": {
		zh: "每累计约 %d 秒语音自动生成一次要点",
		tw: "每累計約 %d 秒語音自動生成一次要點",
		en: "Auto-summarizes roughly every %ds of speech",
		ja: "発話が約 %d 秒たまるごとに自動要約",
		de: "Automatische Zusammenfassung ca. alle %d Sek. Sprache",
		ko: "음성 약 %d초 누적 시 자동 요약",
		es: "Resumen automático aprox. cada %d s de voz",
		fr: "Résumé auto environ toutes les %d s de parole",
	},
	"copilot_copy_failed": {
		zh: "复制失败。",
		tw: "複製失敗。",
		en: "Copy failed.",
		ja: "コピーに失敗しました。",
		de: "Kopieren fehlgeschlagen.",
		ko: "복사에 실패했습니다.",
		es: "Error al copiar.",
		fr: "Échec de la copie.",
	},
	"data_clear_generic_reason": {
		zh: "操作未完成，请稍后重试",
		tw: "操作未完成，請稍後重試",
		en: "operation did not complete, please retry",
		ja: "処理を完了できませんでした。再試行してください",
		de: "Vorgang nicht abgeschlossen, bitte erneut versuchen",
		ko: "작업을 완료하지 못했습니다. 다시 시도해 주세요",
		es: "la operación no se completó, inténtalo de nuevo",
		fr: "l’opération n’a pas abouti, veuillez réessayer",
	},
	"file_drop_image_default_prompt": {
		zh: "请描述并回答关于所附图片的问题。",
		tw: "請描述並回答關於所附圖片的問題。",
		en: "Describe and answer questions about the attached image.",
		ja: "添付された画像について説明し、質問に答えてください。",
		de: "Beschreibe das angehängte Bild und beantworte Fragen dazu.",
		ko: "첨부된 이미지를 설명하고 질문에 답해 주세요.",
		es: "Describe y responde preguntas sobre la imagen adjunta.",
		fr: "Décrivez l’image jointe et répondez aux questions à son sujet.",
	},
	"file_drop_image_no_vision": {
		zh: "当前未连接支持图片的视觉模型，无法发送所附图片。",
		tw: "目前未連線支援圖片的視覺模型，無法傳送所附圖片。",
		en: "No vision-capable model is connected to analyze attached images.",
		ja: "添付画像を解析できるビジョン対応モデルが接続されていません。",
		de: "Es ist kein bildfähiges Vision-Modell verbunden.",
		ko: "첨부 이미지를 분석할 비전 지원 모델이 연결되어 있지 않습니다.",
		es: "No hay ningún modelo de visión conectado para analizar imágenes adjuntas.",
		fr: "Aucun modèle vision connecté ne peut analyser les images jointes.",
	},
	"file_drop_image_encode_failed": {
		zh: "无法处理所附图片，请移除后重试。",
		tw: "無法處理所附圖片，請移除後重試。",
		en: "Unable to process attached image. Please remove it and try again.",
		ja: "添付画像を処理できませんでした。削除して再試行してください。",
		de: "Angehängtes Bild konnte nicht verarbeitet werden. Bitte entfernen und erneut versuchen.",
		ko: "첨부 이미지를 처리할 수 없습니다. 제거 후 다시 시도해 주세요.",
		es: "No se pudo procesar la imagen adjunta. Quítala e inténtalo de nuevo.",
		fr: "Impossible de traiter l’image jointe. Retirez-la et réessayez.",
	},
}

// v0120Text resolves a localized UI string across all 8 concrete languages using the
// v0120 fallback dictionary so Wave B.4 can stay isolated from i18n*.go.
func v0120Text(lang Language, key string) string {
	entry, ok := v0120FallbackDict[key]
	if !ok {
		return key
	}
	return entry.pick(lang)
}

// SourceBadgeKey returns the honest audio-source badge i18n key for Copilot Notes.
// Store builds are strictly mic-only; Direct builds report dual mix only when system audio is enabled.
func SourceBadgeKey(storeBuild, sysAudioEnabled bool) string {
	if storeBuild {
		return "copilot_source_mic_only_store"
	}
	if sysAudioEnabled {
		return "copilot_source_dual_mix"
	}
	return "copilot_source_mic_only_direct"
}

// SourceBadgeKeyForConfig derives the honest audio-source badge key from buildflags and cfg.
func SourceBadgeKeyForConfig(cfg config.Config) string {
	storeBuild := buildflags.IsStoreBuild()
	sysAudioEnabled := !storeBuild && cfg.Audio.EffectiveSystemAudioEnabled()
	return SourceBadgeKey(storeBuild, sysAudioEnabled)
}

// CopilotTranscriptEntry is one timestamped transcript line with no fabricated speaker labels.
type CopilotTranscriptEntry struct {
	Timestamp time.Time
	Text      string
}

// CopilotSummaryResult holds structured rolling summary output for Copilot Notes.
type CopilotSummaryResult struct {
	KeyPoints   []string
	ActionItems []string
	GeneratedAt time.Time
}

// CopilotSummaryFunc summarizes rolling transcript text into key points and action items.
type CopilotSummaryFunc func(ctx context.Context, transcript string) (CopilotSummaryResult, error)

// CopilotNotesOptions configures a thread-safe CopilotNotesController.
type CopilotNotesOptions struct {
	DataDir          string
	SummaryInterval  time.Duration
	MaxEntries       int
	StoreBuild       bool
	SystemAudioOn    bool
	Summarizer       CopilotSummaryFunc
	NowFn            func() time.Time
	SilenceThreshold time.Duration
}

// CopilotNotesSnapshot is an immutable snapshot of CopilotNotesController state.
type CopilotNotesSnapshot struct {
	Running           bool
	Paused            bool
	SensitivePaused   bool
	StartedAt         time.Time
	StoreBuild        bool
	DualSourceActive  bool
	SourceBadgeKey    string
	SummaryInterval   time.Duration
	AccumulatedSpeech time.Duration
	LastSummaryAt     time.Time
	Entries           []CopilotTranscriptEntry
	KeyPoints         []string
	ActionItems       []string
}

// CopilotNotesController is a pure, lock-protected Go controller for Copilot Notes with
// zero UI-thread Signal dependencies.
type CopilotNotesController struct {
	mu                    sync.Mutex
	running               bool
	paused                bool
	sensitivePaused       bool
	startedAt             time.Time
	storeBuild            bool
	dualSourceActive      bool
	entries               []CopilotTranscriptEntry
	maxEntries            int
	summaryInterval       time.Duration
	accumulatedSpeech     time.Duration
	lastSummaryAt         time.Time
	keyPoints             []string
	actionItems           []string
	repo                  *notes.Repository
	summarizer            CopilotSummaryFunc
	summarySeq            uint64
	inflightSummaryCancel context.CancelFunc
	silenceTracker        *silenceAutoPauseTracker
	nowFn                 func() time.Time
}

// NewCopilotNotesController creates a CopilotNotesController backed by notes.Repository
// when DataDir is non-empty.
func NewCopilotNotesController(opts CopilotNotesOptions) (*CopilotNotesController, error) {
	nowFn := opts.NowFn
	if nowFn == nil {
		nowFn = time.Now
	}
	interval := normalizeSummaryInterval(opts.SummaryInterval)
	maxEntries := opts.MaxEntries
	if maxEntries <= 0 {
		maxEntries = DefaultCopilotMaxTranscriptEntries
	}
	storeBuild := opts.StoreBuild || buildflags.IsStoreBuild()
	dualSource := !storeBuild && opts.SystemAudioOn

	var repo *notes.Repository
	if strings.TrimSpace(opts.DataDir) != "" {
		r, err := notes.NewRepository(opts.DataDir)
		if err != nil {
			return nil, err
		}
		repo = r
	}

	return &CopilotNotesController{
		storeBuild:       storeBuild,
		dualSourceActive: dualSource,
		maxEntries:       maxEntries,
		summaryInterval:  interval,
		repo:             repo,
		summarizer:       opts.Summarizer,
		silenceTracker:   newSilenceAutoPauseTracker(opts.SilenceThreshold, nowFn),
		nowFn:            nowFn,
	}, nil
}

func normalizeSummaryInterval(d time.Duration) time.Duration {
	if d <= 0 {
		return DefaultCopilotSummaryInterval
	}
	if d < MinCopilotSummaryInterval {
		return MinCopilotSummaryInterval
	}
	if d > MaxCopilotSummaryInterval {
		return MaxCopilotSummaryInterval
	}
	return d
}

// Start begins or restarts an active Copilot Notes capture session.
func (c *CopilotNotesController) Start() {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.running {
		c.running = true
		c.startedAt = c.nowFn()
	}
	c.paused = false
	if c.silenceTracker != nil {
		c.silenceTracker.Reset()
	}
}

// Pause pauses active recording while preserving all rolling transcript entries and saved files.
func (c *CopilotNotesController) Pause() {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.paused = true
}

// Resume resumes recording without clearing an active sensitive-surface pause.
func (c *CopilotNotesController) Resume() {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.running {
		return
	}
	c.paused = false
	if c.silenceTracker != nil {
		c.silenceTracker.Reset()
	}
}

// SetSensitivePause toggles sensitive-surface protection. When active (e.g., terminal
// protection, sensitive app, or secure input), outbound summarization pauses immediately
// and any in-flight summary context is canceled outside c.mu.
func (c *CopilotNotesController) SetSensitivePause(active bool) {
	if c == nil {
		return
	}
	var cancelFn context.CancelFunc
	c.mu.Lock()
	c.sensitivePaused = active
	if active {
		c.summarySeq++
		cancelFn = c.inflightSummaryCancel
		c.inflightSummaryCancel = nil
	}
	c.mu.Unlock()
	if cancelFn != nil {
		cancelFn()
	}
}

// UpdateAudioSource refreshes honest dual-source badge state while keeping Store builds mic-only.
func (c *CopilotNotesController) UpdateAudioSource(sysAudioEnabled bool) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.dualSourceActive = !c.storeBuild && sysAudioEnabled
}

// SetSummarizer updates the summarization callback under lock.
func (c *CopilotNotesController) SetSummarizer(fn CopilotSummaryFunc) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.summarizer = fn
}

// AppendTranscript appends a rolling timestamped transcript entry (without speaker labels)
// when recording is active and unpaused. Returns true when accumulated speech has reached
// the periodic summary interval and outbound summarization is not paused for privacy.
func (c *CopilotNotesController) AppendTranscript(text string, speechDuration time.Duration) bool {
	if c == nil {
		return false
	}
	cleaned := strings.TrimSpace(text)
	if cleaned == "" {
		return false
	}
	if speechDuration < 0 {
		speechDuration = 0
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.running || c.paused {
		return false
	}
	c.entries = append(c.entries, CopilotTranscriptEntry{
		Timestamp: c.nowFn().UTC(),
		Text:      cleaned,
	})
	if len(c.entries) > c.maxEntries {
		drop := len(c.entries) - c.maxEntries
		remaining := make([]CopilotTranscriptEntry, c.maxEntries)
		copy(remaining, c.entries[drop:])
		c.entries = remaining
	}
	if c.silenceTracker != nil {
		c.silenceTracker.Reset()
	}
	c.accumulatedSpeech += speechDuration
	if c.sensitivePaused {
		return false
	}
	return c.accumulatedSpeech >= c.summaryInterval
}

// ObserveSilence feeds silence detection into the monotonic auto-pause tracker.
// Returns true if continuous silence crossed the threshold and paused active recording.
func (c *CopilotNotesController) ObserveSilence(isSilent bool) bool {
	if c == nil {
		return false
	}
	c.mu.Lock()
	if !c.running || c.paused || c.silenceTracker == nil {
		c.mu.Unlock()
		return false
	}
	shouldPause := c.silenceTracker.Observe(isSilent)
	if shouldPause {
		c.paused = true
	}
	c.mu.Unlock()
	return shouldPause
}

// RequestSummary triggers outbound summarization of the current rolling transcript.
// Fails closed with ErrCopilotSensitivePaused whenever sensitive-surface pause is active.
// Concurrent calls supersede older in-flight summaries so results never apply out of order.
func (c *CopilotNotesController) RequestSummary(ctx context.Context) (CopilotSummaryResult, error) {
	if c == nil {
		return CopilotSummaryResult{}, ErrCopilotNoSummarizer
	}
	if ctx == nil {
		ctx = context.Background()
	}
	c.mu.Lock()
	if c.sensitivePaused {
		c.mu.Unlock()
		return CopilotSummaryResult{}, ErrCopilotSensitivePaused
	}
	summarizer := c.summarizer
	if summarizer == nil {
		c.mu.Unlock()
		return CopilotSummaryResult{}, ErrCopilotNoSummarizer
	}
	transcript := formatTranscriptLines(c.entries)
	if strings.TrimSpace(transcript) == "" {
		c.mu.Unlock()
		return CopilotSummaryResult{GeneratedAt: c.nowFn().UTC()}, nil
	}
	prevCancel := c.inflightSummaryCancel
	c.summarySeq++
	mySeq := c.summarySeq
	reqCtx, reqCancel := context.WithCancel(ctx)
	c.inflightSummaryCancel = reqCancel
	c.mu.Unlock()

	if prevCancel != nil {
		prevCancel()
	}
	defer func() {
		reqCancel()
		c.mu.Lock()
		if c.summarySeq == mySeq {
			c.inflightSummaryCancel = nil
		}
		c.mu.Unlock()
	}()

	res, err := summarizer(reqCtx, transcript)
	if err != nil {
		c.mu.Lock()
		paused := c.sensitivePaused
		c.mu.Unlock()
		if paused {
			return CopilotSummaryResult{}, ErrCopilotSensitivePaused
		}
		return CopilotSummaryResult{}, err
	}
	if res.GeneratedAt.IsZero() {
		res.GeneratedAt = c.nowFn().UTC()
	} else {
		res.GeneratedAt = res.GeneratedAt.UTC()
	}

	cleanPoints := cleanNonEmptyLines(res.KeyPoints)
	cleanTodos := cleanNonEmptyLines(res.ActionItems)

	c.mu.Lock()
	// Re-check sensitive pause and single-flight sequence after async summarization completes.
	if c.sensitivePaused {
		c.mu.Unlock()
		return CopilotSummaryResult{}, ErrCopilotSensitivePaused
	}
	if c.summarySeq != mySeq {
		c.mu.Unlock()
		return CopilotSummaryResult{}, context.Canceled
	}
	c.keyPoints = cleanPoints
	c.actionItems = cleanTodos
	c.lastSummaryAt = res.GeneratedAt
	c.accumulatedSpeech = 0
	c.mu.Unlock()

	res.KeyPoints = append([]string(nil), cleanPoints...)
	res.ActionItems = append([]string(nil), cleanTodos...)
	return res, nil
}

// BuildNote builds a notes.Note snapshot suitable for persistence or Markdown formatting.
func (c *CopilotNotesController) BuildNote(title string) notes.Note {
	if c == nil {
		return notes.Note{}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	trimmedTitle := strings.TrimSpace(title)
	if trimmedTitle == "" {
		trimmedTitle = "Meeting Note"
	}
	ts := c.startedAt
	if ts.IsZero() {
		ts = c.nowFn()
	}
	src := "mic_only"
	if !c.storeBuild && c.dualSourceActive {
		src = "mic_and_system"
	}
	var summaryLines []string
	for _, kp := range c.keyPoints {
		summaryLines = append(summaryLines, "- "+kp)
	}
	return notes.Note{
		Title:       trimmedTitle,
		Timestamp:   ts.UTC(),
		AudioSource: src,
		Summary:     strings.Join(summaryLines, "\n"),
		ActionItems: append([]string(nil), c.actionItems...),
		Transcript:  formatTranscriptLines(c.entries),
	}
}

// SaveNote persists the current Copilot Notes state as an atomic Markdown file via notes.Repository.
func (c *CopilotNotesController) SaveNote(title string) (notes.Entry, error) {
	if c == nil || c.repo == nil {
		return notes.Entry{}, ErrCopilotRepoUnavailable
	}
	note := c.BuildNote(title)
	return c.repo.Save(note)
}

// ListHistory lists saved meeting notes newest first via notes.Repository.
func (c *CopilotNotesController) ListHistory() ([]notes.Entry, error) {
	if c == nil || c.repo == nil {
		return nil, ErrCopilotRepoUnavailable
	}
	return c.repo.List()
}

// ReadNote reads a saved meeting note Markdown file and parses it back into a notes.Note.
func (c *CopilotNotesController) ReadNote(name string) (notes.Note, error) {
	if c == nil || c.repo == nil {
		return notes.Note{}, ErrCopilotRepoUnavailable
	}
	raw, err := c.repo.Read(name)
	if err != nil {
		return notes.Note{}, err
	}
	return parseNoteMarkdown(raw), nil
}

// resetInMemoryState clears rolling timeline, summary, todos, and cancels any in-flight summary
// without altering explicit recording pause state.
func (c *CopilotNotesController) resetInMemoryState() {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.summarySeq++
	cancelFn := c.inflightSummaryCancel
	c.inflightSummaryCancel = nil
	c.entries = nil
	c.keyPoints = nil
	c.actionItems = nil
	c.accumulatedSpeech = 0
	c.lastSummaryAt = time.Time{}
	c.mu.Unlock()
	if cancelFn != nil {
		cancelFn()
	}
}

// ClearHistory deletes saved meeting notes using clearRemoteFn (e.g., BrokerReadClient.ClearDataScope(ctx, "meeting_notes", true))
// when supplied, otherwise falling back to repo.ClearAll(). On success it clears in-memory timeline,
// summary, and action items so a subsequent SaveNote cannot resurrect deleted content.
// Distinct from Pause(): ClearHistory never implicitly pauses active recording.
func (c *CopilotNotesController) ClearHistory(ctx context.Context, clearRemoteFn func(context.Context) (int, error)) (int, error) {
	var (
		n   int
		err error
	)
	if clearRemoteFn != nil {
		n, err = clearRemoteFn(ctx)
	} else {
		if c == nil || c.repo == nil {
			return 0, ErrCopilotRepoUnavailable
		}
		n, err = c.repo.ClearAll()
	}
	if err == nil {
		c.resetInMemoryState()
	}
	return n, err
}

// Snapshot returns a thread-safe immutable copy of current Copilot Notes state.
func (c *CopilotNotesController) Snapshot() CopilotNotesSnapshot {
	if c == nil {
		return CopilotNotesSnapshot{
			StoreBuild:      buildflags.IsStoreBuild(),
			SourceBadgeKey:  SourceBadgeKey(buildflags.IsStoreBuild(), false),
			SummaryInterval: DefaultCopilotSummaryInterval,
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	entries := make([]CopilotTranscriptEntry, len(c.entries))
	copy(entries, c.entries)
	return CopilotNotesSnapshot{
		Running:           c.running,
		Paused:            c.paused,
		SensitivePaused:   c.sensitivePaused,
		StartedAt:         c.startedAt,
		StoreBuild:        c.storeBuild,
		DualSourceActive:  !c.storeBuild && c.dualSourceActive,
		SourceBadgeKey:    SourceBadgeKey(c.storeBuild, !c.storeBuild && c.dualSourceActive),
		SummaryInterval:   c.summaryInterval,
		AccumulatedSpeech: c.accumulatedSpeech,
		LastSummaryAt:     c.lastSummaryAt,
		Entries:           entries,
		KeyPoints:         append([]string(nil), c.keyPoints...),
		ActionItems:       append([]string(nil), c.actionItems...),
	}
}

func formatTranscriptLines(entries []CopilotTranscriptEntry) string {
	if len(entries) == 0 {
		return ""
	}
	var b strings.Builder
	for i, e := range entries {
		if i > 0 {
			b.WriteByte('\n')
		}
		if !e.Timestamp.IsZero() {
			b.WriteByte('[')
			b.WriteString(e.Timestamp.UTC().Format("15:04:05"))
			b.WriteString("] ")
		}
		b.WriteString(e.Text)
	}
	return b.String()
}

func cleanNonEmptyLines(items []string) []string {
	out := make([]string, 0, len(items))
	for _, it := range items {
		t := strings.TrimSpace(it)
		if t != "" {
			out = append(out, t)
		}
	}
	return out
}

// FormatMarkdown renders a notes.Note into clean, portable Markdown with explicit
// "## 核心要点" and "## 待办事项 To-Do" sections.
func FormatMarkdown(note notes.Note) string {
	var b strings.Builder
	title := strings.TrimSpace(note.Title)
	if title == "" {
		title = "Meeting Note"
	}
	b.WriteString("# ")
	b.WriteString(title)
	b.WriteString("\n\n")

	if !note.Timestamp.IsZero() {
		b.WriteString("- **Timestamp:** ")
		b.WriteString(note.Timestamp.UTC().Format(time.RFC3339))
		b.WriteByte('\n')
	}
	src := strings.TrimSpace(note.AudioSource)
	if src == "" {
		src = "mic_only"
	}
	b.WriteString("- **Audio Source:** ")
	b.WriteString(src)
	b.WriteString("\n\n")

	b.WriteString("## 核心要点\n\n")
	summary := strings.TrimSpace(note.Summary)
	if summary == "" {
		b.WriteString("_None_")
	} else {
		b.WriteString(summary)
	}
	b.WriteString("\n\n")

	b.WriteString("## 待办事项 To-Do\n\n")
	todos := cleanNonEmptyLines(note.ActionItems)
	if len(todos) == 0 {
		b.WriteString("- [ ] _None_\n")
	} else {
		for _, item := range todos {
			trimmed := strings.TrimPrefix(item, "- [ ] ")
			trimmed = strings.TrimPrefix(trimmed, "- ")
			b.WriteString("- [ ] ")
			b.WriteString(trimmed)
			b.WriteByte('\n')
		}
	}
	b.WriteByte('\n')

	b.WriteString("## Transcript\n\n")
	tr := strings.TrimSpace(note.Transcript)
	if tr == "" {
		b.WriteString("_None_")
	} else {
		b.WriteString(tr)
	}
	b.WriteByte('\n')
	return b.String()
}

func parseNoteMarkdown(raw string) notes.Note {
	var note notes.Note
	lines := strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n")
	section := ""
	var summaryLines []string
	var transcriptLines []string

	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(trimmed, "# ") && note.Title == "":
			note.Title = strings.TrimSpace(strings.TrimPrefix(trimmed, "# "))
			continue
		case strings.HasPrefix(trimmed, "- **Timestamp:** "):
			rawTS := strings.TrimSpace(strings.TrimPrefix(trimmed, "- **Timestamp:** "))
			if ts, err := time.Parse(time.RFC3339, rawTS); err == nil {
				note.Timestamp = ts.UTC()
			}
			continue
		case strings.HasPrefix(trimmed, "- **Audio Source:** "):
			note.AudioSource = strings.TrimSpace(strings.TrimPrefix(trimmed, "- **Audio Source:** "))
			continue
		case strings.HasPrefix(trimmed, "## "):
			heading := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(trimmed, "## ")))
			switch {
			case strings.Contains(heading, "summary") || strings.Contains(heading, "key points") || strings.Contains(heading, "核心要点"):
				section = "summary"
			case strings.Contains(heading, "action") || strings.Contains(heading, "to-do") || strings.Contains(heading, "待办"):
				section = "todo"
			case strings.Contains(heading, "transcript") || strings.Contains(heading, "转写"):
				section = "transcript"
			default:
				section = ""
			}
			continue
		}

		switch section {
		case "summary":
			if trimmed == "_None_" {
				continue
			}
			if trimmed != "" || len(summaryLines) > 0 {
				summaryLines = append(summaryLines, line)
			}
		case "todo":
			if strings.HasPrefix(trimmed, "- ") {
				item := strings.TrimSpace(strings.TrimPrefix(trimmed, "- "))
				item = strings.TrimSpace(strings.TrimPrefix(item, "[ ] "))
				item = strings.TrimSpace(strings.TrimPrefix(item, "[x] "))
				if item != "" && item != "_None_" {
					note.ActionItems = append(note.ActionItems, item)
				}
			}
		case "transcript":
			if trimmed == "_None_" {
				continue
			}
			if trimmed != "" || len(transcriptLines) > 0 {
				transcriptLines = append(transcriptLines, line)
			}
		}
	}

	note.Summary = strings.TrimSpace(strings.Join(summaryLines, "\n"))
	note.Transcript = strings.TrimSpace(strings.Join(transcriptLines, "\n"))
	return note
}

// CopilotNotesHistory wraps saved note entries in a comparable pointer payload for ui.Signal.
type CopilotNotesHistory struct {
	Items []notes.Entry
}

// CopilotNotesUIState holds UI-thread-only signals for rendering the Copilot Notes panel.
// Never mutate these signals off the owning window's UI thread (use ui.Context.Post).
type CopilotNotesUIState struct {
	Snapshot      *ui.Signal[*CopilotNotesSnapshot]
	History       *ui.Signal[*CopilotNotesHistory]
	ClearPending  *ui.Signal[bool]
	CopyFeedback  *ui.Signal[string]
	StatusMessage *ui.Signal[string]
	StatusIsError *ui.Signal[bool]
}

// NewCopilotNotesUIState initializes reactive signals for Copilot Notes UI rendering.
func NewCopilotNotesUIState(initial CopilotNotesSnapshot) *CopilotNotesUIState {
	snapCopy := initial
	return &CopilotNotesUIState{
		Snapshot:      ui.NewSignal(&snapCopy),
		History:       ui.NewSignal(&CopilotNotesHistory{}),
		ClearPending:  ui.NewSignal(false),
		CopyFeedback:  ui.NewSignal(""),
		StatusMessage: ui.NewSignal(""),
		StatusIsError: ui.NewSignal(false),
	}
}

// SetSnapshot updates the reactive snapshot signal with a defensive copy.
func (st *CopilotNotesUIState) SetSnapshot(snap CopilotNotesSnapshot) {
	if st == nil || st.Snapshot == nil {
		return
	}
	cp := snap
	st.Snapshot.Set(&cp)
}

// SetHistory updates the reactive saved-history signal with a defensive slice copy.
func (st *CopilotNotesUIState) SetHistory(entries []notes.Entry) {
	if st == nil || st.History == nil {
		return
	}
	cp := make([]notes.Entry, len(entries))
	copy(cp, entries)
	st.History.Set(&CopilotNotesHistory{Items: cp})
}

// CopilotNotesCallbacks wires user actions from the Copilot Notes view back to the host.
type CopilotNotesCallbacks struct {
	OnToggleStart   func()
	OnTogglePause   func()
	OnSummarizeNow  func()
	OnSaveNote      func()
	OnSelectHistory func(entry notes.Entry)
	OnClearHistory  func()
	OnCopyMarkdown  func(markdown string)
}

// renderCopilotNotesContent renders the Copilot Notes panel using MyGo 1.0 Signals.
// Pause/Resume and Clear History are rendered as distinct controls with separate confirmation.
func renderCopilotNotesContent(ctx *ui.Context, c Copy, lang Language, state *CopilotNotesUIState, callbacks CopilotNotesCallbacks) {
	_ = c
	if state == nil {
		state = NewCopilotNotesUIState(CopilotNotesSnapshot{
			StoreBuild:      buildflags.IsStoreBuild(),
			SourceBadgeKey:  SourceBadgeKey(buildflags.IsStoreBuild(), false),
			SummaryInterval: DefaultCopilotSummaryInterval,
		})
	}

	ui.Column().Style(s.Width(s.Fill), s.Gap(12)).Children(func() {
		ui.Dynamic(func() {
			snap := CopilotNotesSnapshot{
				StoreBuild:      buildflags.IsStoreBuild(),
				SourceBadgeKey:  SourceBadgeKey(buildflags.IsStoreBuild(), false),
				SummaryInterval: DefaultCopilotSummaryInterval,
			}
			if state.Snapshot != nil {
				if cur := state.Snapshot.Get(); cur != nil {
					snap = *cur
				}
			}
			badgeKey := snap.SourceBadgeKey
			if badgeKey == "" {
				badgeKey = SourceBadgeKey(snap.StoreBuild, !snap.StoreBuild && snap.DualSourceActive)
			}
			badgeText := v0120Text(lang, badgeKey)

			statusKey := "copilot_status_idle"
			statusBg := tokSurfaceSubtle
			statusFg := tokInkSecondary
			switch {
			case snap.SensitivePaused:
				statusKey = "copilot_status_sensitive_paused"
				statusBg = tokStatusWarnBg
				statusFg = tokStatusWarnFg
			case snap.Running && snap.Paused:
				statusKey = "copilot_status_paused"
				statusBg = tokStatusWarnBg
				statusFg = tokStatusWarnFg
			case snap.Running:
				statusKey = "copilot_status_recording"
				statusBg = tokStatusOKBg
				statusFg = tokStatusOKFg
			}

			// Header card: title, honest source badge, recording state, and controls.
			ui.Column().Style(styleCard, s.Gap(10)).Children(func() {
				ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(10)).Children(func() {
					renderIconTile(iconMessage, tokAccentSoft, tokAccentInk)
					ui.Column().Style(s.Gap(2), s.Grow(1), s.MinWidth(0)).Children(func() {
						ui.Text(v0120Text(lang, "copilot_notes_title")).Style(styleBodyLabel)
						ui.Text(v0120Text(lang, "copilot_notes_subtitle")).Style(styleMutedCaption)
					})
					ui.Row().Style(s.Padding(s.Pad(4, 10)), s.Radius(999), s.Background(tokAccentSoft), s.NoShrink(true)).Children(func() {
						ui.Text(badgeText).Style(s.FontSize(11.5), s.FontWeight(s.Medium), s.TextColor(tokAccentInk), s.NoWrap(true))
					})
				})

				ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(8)).Children(func() {
					ui.Row().Style(s.Padding(s.Pad(3, 9)), s.Radius(999), s.Background(statusBg), s.NoShrink(true)).Children(func() {
						ui.Text(v0120Text(lang, statusKey)).Style(s.FontSize(11.5), s.FontWeight(s.Medium), s.TextColor(statusFg), s.NoWrap(true))
					})
					secs := int(snap.SummaryInterval / time.Second)
					if secs <= 0 {
						secs = int(DefaultCopilotSummaryInterval / time.Second)
					}
					ui.Text(fmt.Sprintf(v0120Text(lang, "copilot_auto_summary_hint_fmt"), secs)).Style(styleMutedCaption)
				})

				if snap.SensitivePaused {
					ui.Row().Style(s.Width(s.Fill), s.Padding(s.Pad(8, 12)), s.Radius(10), s.Background(tokStatusWarnBg), s.Align(s.Center), s.Gap(8)).Children(func() {
						ui.Text(v0120Text(lang, "copilot_sensitive_banner")).Style(s.FontSize(12), s.FontWeight(s.Medium), s.TextColor(tokStatusWarnFg))
					})
				}

				ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(8)).Children(func() {
					if !snap.Running {
						startLbl := v0120Text(lang, "copilot_btn_start")
						ui.Row().Style(stylePrimaryPillBtn, s.NoShrink(true)).Label(startLbl).OnClick(func() {
							if callbacks.OnToggleStart != nil {
								callbacks.OnToggleStart()
							}
						}).Children(func() {
							ui.Text(startLbl).Style(s.FontSize(12.5), s.FontWeight(s.Semibold), s.TextColor(tokOnPrimary), s.NoWrap(true))
						})
					} else {
						pauseKey := "copilot_btn_pause"
						if snap.Paused {
							pauseKey = "copilot_btn_resume"
						}
						pauseLbl := v0120Text(lang, pauseKey)
						ui.Row().Style(stylePrimaryPillBtn, s.NoShrink(true)).Label(pauseLbl).OnClick(func() {
							if callbacks.OnTogglePause != nil {
								callbacks.OnTogglePause()
							}
						}).Children(func() {
							ui.Text(pauseLbl).Style(s.FontSize(12.5), s.FontWeight(s.Semibold), s.TextColor(tokOnPrimary), s.NoWrap(true))
						})
					}

					sumLbl := v0120Text(lang, "copilot_btn_summarize")
					ui.Row().Style(styleGhostPillBtn, s.NoShrink(true)).Label(sumLbl).Disabled(snap.SensitivePaused).OnClick(func() {
						if snap.SensitivePaused || callbacks.OnSummarizeNow == nil {
							return
						}
						callbacks.OnSummarizeNow()
					}).Children(func() {
						fg := tokInkPrimary
						if snap.SensitivePaused {
							fg = tokInkMuted
						}
						ui.Text(sumLbl).Style(s.FontSize(12), s.FontWeight(s.Medium), s.TextColor(fg), s.NoWrap(true))
					})

					saveLbl := v0120Text(lang, "copilot_btn_save")
					ui.Row().Style(styleGhostPillBtn, s.NoShrink(true)).Label(saveLbl).OnClick(func() {
						if callbacks.OnSaveNote != nil {
							callbacks.OnSaveNote()
						}
					}).Children(func() {
						ui.Text(saveLbl).Style(s.FontSize(12), s.FontWeight(s.Medium), s.TextColor(tokInkPrimary), s.NoWrap(true))
					})

					copyLbl := v0120Text(lang, "copilot_btn_copy_md")
					ui.Row().Style(styleGhostPillBtn, s.NoShrink(true)).Label(copyLbl).OnClick(func() {
						md := FormatMarkdown(buildNoteFromSnapshot(snap, v0120Text(lang, "copilot_default_title")))
						if callbacks.OnCopyMarkdown != nil {
							callbacks.OnCopyMarkdown(md)
						}
						if ctx != nil {
							ctx.WriteClipboardThen(md, func(err error) {
								if state.CopyFeedback == nil {
									return
								}
								if err != nil {
									state.CopyFeedback.Set(v0120Text(lang, "copilot_copy_failed"))
									return
								}
								state.CopyFeedback.Set(v0120Text(lang, "copilot_btn_copied"))
							})
						}
					}).Children(func() {
						ui.Text(copyLbl).Style(s.FontSize(12), s.FontWeight(s.Medium), s.TextColor(tokInkPrimary), s.NoWrap(true))
					})
				})

				ui.Text(v0120Text(lang, "copilot_pause_keeps_history_hint")).Style(styleMutedCaption)

				if state.CopyFeedback != nil {
					if fb := strings.TrimSpace(state.CopyFeedback.Get()); fb != "" {
						ui.Text(fb).Style(s.FontSize(12), s.FontWeight(s.Medium), s.TextColor(tokStatusOKFg))
					}
				}
				if state.StatusMessage != nil {
					if msg := strings.TrimSpace(state.StatusMessage.Get()); msg != "" {
						col := tokStatusOKFg
						if state.StatusIsError != nil && state.StatusIsError.Get() {
							col = tokStatusDangerFg
						}
						ui.Text(msg).Style(s.FontSize(12), s.FontWeight(s.Medium), s.TextColor(col))
					}
				}
			})

			// Structured Key Points & To-Do card.
			ui.Column().Style(styleCard, s.Gap(8)).Children(func() {
				ui.Text(v0120Text(lang, "copilot_section_key_points")).Style(styleBodyLabel)
				if len(snap.KeyPoints) == 0 {
					ui.Text(v0120Text(lang, "copilot_empty_summary")).Style(styleMutedCaption)
				} else {
					for _, kp := range snap.KeyPoints {
						ui.Text("• "+kp).Style(s.FontSize(13), s.TextColor(tokInkPrimary))
					}
				}

				renderGlacierDivider()
				ui.Text(v0120Text(lang, "copilot_section_todos")).Style(styleBodyLabel)
				if len(snap.ActionItems) == 0 {
					ui.Text(v0120Text(lang, "copilot_empty_todos")).Style(styleMutedCaption)
				} else {
					for _, item := range snap.ActionItems {
						ui.Text("☐ "+item).Style(s.FontSize(13), s.TextColor(tokInkPrimary))
					}
				}
			})

			// Rolling timestamped transcript card (no fabricated speaker labels).
			ui.Column().Style(styleCard, s.Gap(6)).Children(func() {
				ui.Text(v0120Text(lang, "copilot_section_transcript")).Style(styleBodyLabel)
				if len(snap.Entries) == 0 {
					ui.Text(v0120Text(lang, "copilot_empty_transcript")).Style(styleMutedCaption)
				} else {
					for _, entry := range snap.Entries {
						line := entry.Text
						if !entry.Timestamp.IsZero() {
							line = "[" + entry.Timestamp.UTC().Format("15:04:05") + "] " + entry.Text
						}
						ui.Text(line).Style(s.FontSize(12.5), s.TextColor(tokInkSecondary))
					}
				}
			})

			// Saved history card with separate inline-confirmed Clear History control.
			ui.Column().Style(styleCard, s.Gap(8)).Children(func() {
				pending := state.ClearPending != nil && state.ClearPending.Get()
				ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(8)).Children(func() {
					ui.Text(v0120Text(lang, "copilot_section_history")).Style(styleBodyLabel, s.Grow(1))
					if pending {
						cancelLbl := v0120Text(lang, "copilot_btn_cancel")
						ui.Row().Style(styleGhostPillBtn, s.NoShrink(true)).Label(cancelLbl).OnClick(func() {
							if state.ClearPending != nil {
								state.ClearPending.Set(false)
							}
						}).Children(func() {
							ui.Text(cancelLbl).Style(s.FontSize(12), s.FontWeight(s.Medium), s.TextColor(tokInkSecondary), s.NoWrap(true))
						})
					}
					clearKey := "copilot_btn_clear_history"
					clearFg := tokInkPrimary
					if pending {
						clearKey = "copilot_btn_confirm_clear"
						clearFg = tokStatusDangerFg
					}
					clearLbl := v0120Text(lang, clearKey)
					ui.Row().Style(styleGhostPillBtn, s.NoShrink(true)).Label(clearLbl).OnClick(func() {
						if !pending {
							if state.ClearPending != nil {
								state.ClearPending.Set(true)
							}
							return
						}
						if state.ClearPending != nil {
							state.ClearPending.Set(false)
						}
						if callbacks.OnClearHistory != nil {
							callbacks.OnClearHistory()
						}
					}).Children(func() {
						ui.Text(clearLbl).Style(s.FontSize(12), s.FontWeight(s.Medium), s.TextColor(clearFg), s.NoWrap(true))
					})
				})

				var history []notes.Entry
				if state.History != nil {
					if cur := state.History.Get(); cur != nil {
						history = cur.Items
					}
				}
				if len(history) == 0 {
					ui.Text(v0120Text(lang, "copilot_empty_history")).Style(styleMutedCaption)
				} else {
					for _, item := range history {
						entry := item
						label := strings.TrimSpace(entry.Title)
						if label == "" {
							label = entry.Filename
						}
						ui.Row().Style(s.Width(s.Fill), s.Padding(s.Pad(6, 10)), s.Radius(8), s.Background(tokSurfaceSubtle), s.Align(s.Center), s.Gap(8)).Label(label).OnClick(func() {
							if callbacks.OnSelectHistory != nil {
								callbacks.OnSelectHistory(entry)
							}
						}).Children(func() {
							ui.Text(label).Style(s.FontSize(12.5), s.FontWeight(s.Medium), s.TextColor(tokInkPrimary), s.Grow(1))
							if !entry.ModTime.IsZero() {
								ui.Text(entry.ModTime.UTC().Format("2006-01-02 15:04")).Style(s.FontSize(11.5), s.TextColor(tokInkMuted), s.NoShrink(true))
							}
						})
					}
				}
			})
		})
	})
}

func buildNoteFromSnapshot(snap CopilotNotesSnapshot, defaultTitle string) notes.Note {
	title := strings.TrimSpace(defaultTitle)
	if title == "" {
		title = "Meeting Note"
	}
	src := "mic_only"
	if !snap.StoreBuild && snap.DualSourceActive {
		src = "mic_and_system"
	}
	var summaryLines []string
	for _, kp := range snap.KeyPoints {
		summaryLines = append(summaryLines, "- "+kp)
	}
	return notes.Note{
		Title:       title,
		Timestamp:   snap.StartedAt,
		AudioSource: src,
		Summary:     strings.Join(summaryLines, "\n"),
		ActionItems: append([]string(nil), snap.ActionItems...),
		Transcript:  formatTranscriptLines(snap.Entries),
	}
}
