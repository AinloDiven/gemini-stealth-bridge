package gemini

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"strings"
	"time"

	"github.com/azrinaldi/gemini-stealth-bridge/internal/proto"
	"github.com/google/uuid"
)

// WebChannelAttachment binds an uploaded file to a per-turn lowercase UUID so
// ofs=0 (leaves.f1.f4) and ofs=1 (m2.f9.f3.f3) reference the exact same handle.
type WebChannelAttachment struct {
	UploadedFile
	UUID string
}

func prepareWebChannelAttachments(files []UploadedFile) []WebChannelAttachment {
	if len(files) == 0 {
		return nil
	}
	out := make([]WebChannelAttachment, 0, len(files))
	for _, f := range files {
		if strings.TrimSpace(f.Path) == "" {
			continue
		}
		out = append(out, WebChannelAttachment{
			UploadedFile: f,
			UUID:         strings.ToLower(uuid.NewString()),
		})
	}
	return out
}

func webChannelAttachmentKindForMIME(mimeType string) int {
	m := strings.ToLower(strings.TrimSpace(mimeType))
	if semi := strings.IndexByte(m, ';'); semi >= 0 {
		m = strings.TrimSpace(m[:semi])
	}
	switch {
	case strings.HasPrefix(m, "image/"):
		return 1
	case strings.HasPrefix(m, "video/"):
		return 2
	case strings.HasPrefix(m, "audio/"):
		return 4
	case m == "application/pdf":
		return 11
	case m == "application/vnd.google-apps.spreadsheet", m == "application/vnd.google-apps.ritz":
		return 6
	case m == "application/vnd.ms-excel", m == "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet":
		return 7
	case m == "application/vnd.google-apps.document", m == "application/vnd.google-apps.kix":
		return 8
	case m == "application/zip", m == "application/gzip", m == "application/x-gzip":
		return 9
	case m == "application/msword",
		m == "application/vnd.openxmlformats-officedocument.wordprocessingml.document",
		m == "application/vnd.openxmlformats-officedocument.wordprocessingml.template":
		return 10
	case m == "application/vnd.google-apps.presentation", m == "application/vnd.google-apps.punch":
		return 13
	default:
		return 3
	}
}

func writeWebChannelAttachment(w *proto.Writer, f WebChannelAttachment) {
	w.Message(1, func(meta *proto.Writer) {
		meta.String(1, f.Path)
		meta.Uint(2, uint64(webChannelAttachmentKindForMIME(f.MimeType)))
		if strings.TrimSpace(f.MimeType) != "" {
			meta.String(4, f.MimeType)
		}
		if strings.TrimSpace(f.UUID) != "" {
			meta.String(5, f.UUID)
		}
	})
	if strings.TrimSpace(f.Filename) != "" {
		w.String(2, f.Filename)
	}
}

// NewWebChannelUUID returns a random RFC 4122 v4 UUID string (uppercase, matching
// the Gemini web app's request and client UUID format).
func NewWebChannelUUID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("%08X-0000-4000-8000-%012X", time.Now().Unix(), time.Now().UnixNano()&0xffffffffffff)
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08X-%04X-%04X-%04X-%012X", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// SessionConfigParams configures the WebChannel ofs=0 session payload (f1.f8).
type SessionConfigParams struct {
	Language        string
	ConfigUUID      string
	Proof           string
	Salt            string
	CID             string
	ContextToken    string
	Turn            int
	ModelNumber     int
	ThinkingLevel   int
	OmitThinking    bool
	Temporary       bool
	DisableTools    bool
	PersonalContext string
	Files           []WebChannelAttachment
}

func webChannelShouldOmitThinking(model *ModelInfo) bool {
	return model != nil && model.ThinkingPolicyKnown && len(model.ThinkingLevels) == 0
}

// BuildWebChannelExtHeaders builds the x-goog-ext-*-bin and content-type
// headers embedded in $httpHeaders during the WebChannel handshake.
func BuildWebChannelExtHeaders(
	model *ModelInfo,
	thinkLvl int,
	lang, configUUID, clientUUID, buildLabel, timezone string,
	now time.Time,
) [][2]string {
	if strings.TrimSpace(lang) == "" {
		lang = "en"
	}
	if strings.TrimSpace(buildLabel) == "" {
		buildLabel = DefaultBL
	}
	if strings.TrimSpace(timezone) == "" {
		timezone = "UTC"
	}
	if thinkLvl <= 0 {
		thinkLvl = 1
	}
	if now.IsZero() {
		now = time.Now()
	}

	var modelHash string
	capVal := 2
	capField := 12
	modelNumber := 1
	if model != nil {
		modelHash = model.ModelID
		if model.Capacity > 0 {
			capVal = model.Capacity
		}
		if model.CapacityField == 13 {
			capField = 13
		}
		if model.ModelNumber > 0 {
			modelNumber = model.ModelNumber
		}
	}

	var main proto.Writer
	main.Uint(1, 1)
	if modelHash != "" {
		main.String(5, modelHash)
	}
	main.String(7, lang)
	main.Uint(8, 0)
	main.Raw(9, []byte{0x04, 0x21, 0x16, 0x05, 0x06, 0x08, 0x10, 0x13, 0x14, 0x26, 0x29, 0x2b, 0x34})
	main.Uint(capField, uint64(capVal))
	main.Uint(15, uint64(modelNumber))
	if !webChannelShouldOmitThinking(model) {
		main.Uint(16, uint64(thinkLvl))
	}
	if clientUUID != "" {
		main.String(17, clientUUID)
	}
	main.Message(18, func(w *proto.Writer) {
		w.String(1, buildLabel)
		w.Message(5, func(x *proto.Writer) {
			x.Uint(1, 3)
		})
	})
	main.Message(20, func(w *proto.Writer) {
		w.Message(1, func(x *proto.Writer) {
			x.Uint(1, 13)
			x.Uint(2, 446000000)
		})
		w.Message(2, func(x *proto.Writer) {
			x.Uint(1, uint64(now.Unix()))
			x.Uint(2, 121000000)
		})
		w.String(3, timezone)
	})
	main.String(28, timezone)
	main.Message(29, func(w *proto.Writer) {
		w.Uint(1, 1)
		w.Uint(5, 6)
	})

	var h73010989 proto.Writer
	h73010989.Uint(1, 0)

	var h525005358 proto.Writer
	h525005358.String(1, configUUID)
	h525005358.Uint(2, 1)

	var h73010990 proto.Writer
	h73010990.Uint(1, 0)
	h73010990.Uint(2, 0)
	h73010990.Uint(3, 0)

	enc := base64.StdEncoding.EncodeToString
	return [][2]string{
		{"x-goog-ext-525001261-bin", enc(main.Bytes())},
		{"x-goog-ext-73010989-bin", enc(h73010989.Bytes())},
		{"x-goog-ext-525005358-bin", enc(h525005358.Bytes())},
		{"x-goog-ext-73010990-bin", enc(h73010990.Bytes())},
		{"X-WebChannel-Content-Type", "application/x-protobuf"},
	}
}

// BuildWAAField8 constructs the f1.f8 protobuf value for ofs=0 session config.
func BuildWAAField8(p SessionConfigParams) []byte {
	lang := strings.TrimSpace(p.Language)
	if lang == "" {
		lang = "en"
	}
	salt := strings.TrimSpace(p.Salt)
	if salt == "" {
		salt = randomHexBytes(16)
	}
	modelNumber := p.ModelNumber
	if modelNumber <= 0 {
		modelNumber = 1
	}
	thinkLvl := p.ThinkingLevel
	if thinkLvl <= 0 {
		thinkLvl = 1
	}
	turn := 0
	if p.CID != "" && p.Turn > 0 {
		turn = p.Turn
	}
	var disableTools uint64
	if p.DisableTools {
		disableTools = 1
	}
	var personalCtxDisabled uint64
	switch strings.ToLower(strings.TrimSpace(p.PersonalContext)) {
	case "off":
		personalCtxDisabled = 1
	case "on":
		personalCtxDisabled = 0
	default:
		personalCtxDisabled = 0
	}

	var leaves proto.Writer
	leaves.Message(1, func(w *proto.Writer) {
		w.Raw(1, nil)
		w.Uint(2, 0)
		for _, f := range p.Files {
			w.Message(4, func(af *proto.Writer) {
				writeWebChannelAttachment(af, f)
			})
		}
		w.Uint(7, 0)
	})
	leaves.Message(2, func(w *proto.Writer) {
		w.String(1, lang)
	})
	if p.Proof != "" {
		leaves.String(4, p.Proof)
	}
	leaves.String(5, salt)
	leaves.Message(7, func(w *proto.Writer) {
		w.Uint(1, 1)
	})
	leaves.Uint(8, 1)
	leaves.Uint(11, 1)
	leaves.Uint(12, disableTools)
	leaves.Message(18, func(w *proto.Writer) {
		w.Message(1, func(x *proto.Writer) {
			x.Uint(1, uint64(turn))
		})
	})
	leaves.Uint(19, 0)
	leaves.Message(23, func(w *proto.Writer) {
		w.Message(8, func(x *proto.Writer) {
			x.Uint(1, 1)
			x.Uint(5, 6)
		})
	})
	leaves.Uint(28, 1)
	leaves.Raw(31, []byte{0x04, 0x34, 0x1b, 0x1c, 0x30, 0x36, 0x10, 0x13, 0x0c, 0x29})
	leaves.Message(42, func(w *proto.Writer) {
		w.Uint(1, 1)
	})
	if p.Temporary {
		leaves.Uint(46, 1)
	}
	leaves.Uint(50, 0)
	leaves.Uint(54, 0)
	leaves.String(60, p.ConfigUUID)
	leaves.Raw(62, nil)
	leaves.Uint(68, personalCtxDisabled)
	leaves.Uint(69, 2)
	if p.CID != "" {
		leaves.Message(72, func(w *proto.Writer) {
			w.String(1, p.CID)
			if p.ContextToken != "" {
				w.String(8, p.ContextToken)
			}
		})
	}
	leaves.Uint(80, uint64(modelNumber))
	if !p.OmitThinking {
		leaves.Uint(81, uint64(thinkLvl))
	}
	leaves.Uint(92, 1)
	leaves.Uint(97, 1)
	leaves.Uint(99, 1)

	var value proto.Writer
	value.Message(5, func(w *proto.Writer) {
		w.Raw(1, leaves.Bytes())
		w.Uint(4, 1)
	})
	return value.Bytes()
}

// BuildWebChannelConfig builds the ofs=0 request payload.
func BuildWebChannelConfig(modelHash, lang, configUUID string, waaField8 []byte) []byte {
	if strings.TrimSpace(lang) == "" {
		lang = "en"
	}
	var f1 proto.Writer
	f1.Uint(1, 1)
	if modelHash != "" {
		f1.String(2, modelHash)
	}
	f1.String(3, lang)
	f1.String(4, configUUID)
	f1.Message(5, func(w *proto.Writer) {
		w.Uint(1, 1)
		w.Uint(5, 6)
	})

	var inner proto.Writer
	inner.Raw(1, f1.Bytes())
	inner.Uint(2, 0)
	if len(waaField8) > 0 {
		inner.Raw(8, waaField8)
	}

	var w proto.Writer
	w.Raw(1, inner.Bytes())
	return w.Bytes()
}

// BuildWebChannelPrompt builds the ofs=1 request payload carrying the user prompt.
func BuildWebChannelPrompt(text string, seq uint64) []byte {
	return BuildWebChannelPromptWithFiles(text, seq, nil)
}

// BuildWebChannelPromptWithFiles builds the ofs=1 request payload carrying the
// user prompt and any uploaded attachment references (m2.f9.f3.f3).
func BuildWebChannelPromptWithFiles(text string, seq uint64, files []WebChannelAttachment) []byte {
	var w proto.Writer
	w.Message(2, func(m2 *proto.Writer) {
		m2.Uint(1, seq)
		m2.Message(9, func(m9 *proto.Writer) {
			m9.String(1, text)
			for _, f := range files {
				m9.Message(3, func(m3 *proto.Writer) {
					m3.Message(3, func(inner *proto.Writer) {
						writeWebChannelAttachment(inner, f)
					})
				})
			}
		})
	})
	return w.Bytes()
}

// BuildWebChannelAck builds the ofs=2 acknowledgement payload.
func BuildWebChannelAck() []byte {
	var w proto.Writer
	w.Raw(4, []byte{0x08, 0x01})
	return w.Bytes()
}

// ProofFromField8 extracts the WAA proof string (leaf 4) from an encoded field-8 block.
func ProofFromField8(f8 []byte) (string, bool) {
	top, err := proto.Decode(f8)
	if err != nil {
		return "", false
	}
	f5, ok, err := proto.SubMessage(top, 5)
	if err != nil || !ok {
		return "", false
	}
	leaves, ok, err := proto.SubMessage(f5, 1)
	if err != nil || !ok {
		return "", false
	}
	f4, ok := proto.Get(leaves, 4)
	if !ok || len(f4.Bytes) == 0 {
		return "", false
	}
	return string(f4.Bytes), true
}

func randomHexBytes(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("%032x", time.Now().UnixNano())
	}
	return hex.EncodeToString(b)
}
