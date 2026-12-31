package gemini

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"log"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/azrinaldi/gemini-stealth-bridge/internal/proof"
	"github.com/azrinaldi/gemini-stealth-bridge/internal/proto"
	"github.com/azrinaldi/gemini-stealth-bridge/internal/transport"
	"github.com/azrinaldi/gemini-stealth-bridge/internal/webchannel"
)

// WebChannelTurnParams configures a standalone WebChannel processSession turn.
type WebChannelTurnParams struct {
	StealthClient   *transport.StealthClient
	ProofClient     *proof.Client
	CookieHeader    string
	Identity        webchannel.IdentityHeaders
	ClientUUID      string
	BuildLabel      string
	Timezone        string
	Model           *ModelInfo
	ThinkingLevel   int
	Temporary       bool
	Language        string
	Metadata        []any
	Turn            int
	Files           []UploadedFile
	DisableTools    bool
	PersonalContext string
	NoFrameTimeout  time.Duration
	RefreshProof    bool
	Prompt          string
}

const (
	webChannelPostDoneGrace      = 2 * time.Second
	webChannelPollTimeout        = 3 * time.Second
	webChannelMaxStreamReopens   = 24
	webChannelMaxEmptyEOFs       = 2
	webChannelEmptyEOFBackoff    = 50 * time.Millisecond
	webChannelSlowFirstFrameLog  = 30 * time.Second
	webChannelMaxTraceEvents     = 48
)

var webChannelConfigAckWait = 2 * time.Second

type wcFrameTrace struct {
	mu       sync.Mutex
	start    time.Time
	events   []string
	dropped  int
	unparsed int
}

func newWCFrameTrace(start time.Time) *wcFrameTrace {
	return &wcFrameTrace{start: start, events: make([]string, 0, 16)}
}

func (t *wcFrameTrace) add(tag string) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.events) >= webChannelMaxTraceEvents {
		t.dropped++
		return
	}
	sec := time.Since(t.start).Seconds()
	t.events = append(t.events, fmt.Sprintf("%.1fs:%s", sec, tag))
}

func (t *wcFrameTrace) addUnparsed(aid int64, reason string, raw []byte) {
	if t == nil {
		return
	}
	tagSummary := ""
	if len(raw) > 0 {
		if fields, err := proto.Decode(raw); err == nil && len(fields) > 0 {
			parts := make([]string, 0, min(len(fields), 6))
			for i, f := range fields {
				if i >= 6 {
					parts = append(parts, "...")
					break
				}
				parts = append(parts, strconv.Itoa(f.Num)+":"+strconv.Itoa(f.Wire))
			}
			tagSummary = ",tags=" + strings.Join(parts, ",")
		}
	}
	t.mu.Lock()
	t.unparsed++
	if len(t.events) < webChannelMaxTraceEvents {
		sec := time.Since(t.start).Seconds()
		t.events = append(t.events, fmt.Sprintf("%.1fs:%s@%d(len=%d%s)", sec, reason, aid, len(raw), tagSummary))
	} else {
		t.dropped++
	}
	t.mu.Unlock()
}

func (t *wcFrameTrace) unparsedCount() int {
	if t == nil {
		return 0
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.unparsed
}

func (t *wcFrameTrace) summary() string {
	if t == nil {
		return ""
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.dropped > 0 {
		return strings.Join(t.events, " ") + fmt.Sprintf(" (+%d more)", t.dropped)
	}
	return strings.Join(t.events, " ")
}

func webChannelActionSignature(a *ActionStatus) string {
	if a == nil {
		return ""
	}
	return a.ToolID + "|" + a.ToolTitle + "|" + a.ThinkingTitle + "|" + a.BranchTitle + "|" + a.StatusTemplate
}

func runWebChannelTurn(
	ctx context.Context,
	p WebChannelTurnParams,
	onFrame func(update *LineParseResult) error,
) (*StreamResponse, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if p.StealthClient == nil {
		return nil, transport.NewUpstreamError("webchannel turn missing StealthClient", 500, "internal_error", nil, nil)
	}
	if p.ProofClient == nil {
		return nil, transport.NewUpstreamError("WAA proof bridge is not configured", 503, "proof_unavailable", nil, nil)
	}

	proofRes, err := p.ProofClient.Proof(ctx, p.Prompt, "", p.RefreshProof)
	if err != nil {
		if ctx.Err() != nil {
			return nil, transport.NewUpstreamError("request cancelled", 499, "client_cancelled", nil, err)
		}
		return nil, transport.NewUpstreamError("WAA proof unavailable: "+err.Error(), 503, "proof_unavailable", nil, err)
	}

	sendPrompt := p.Prompt
	if proofRes.Text != "" && proofRes.Text != p.Prompt {
		sendPrompt = proofRes.Text
	}

	lang := strings.TrimSpace(p.Language)
	if lang == "" {
		lang = "en"
	}
	clientUUID := strings.TrimSpace(p.ClientUUID)
	if clientUUID == "" {
		clientUUID = NewWebChannelUUID()
	}
	configUUID := NewWebChannelUUID()
	thinkLvl := p.ThinkingLevel
	if thinkLvl <= 0 {
		thinkLvl = 1
	}

	var modelHash string
	modelNumber := 1
	if p.Model != nil {
		modelHash = p.Model.ModelID
		if p.Model.ModelNumber > 0 {
			modelNumber = p.Model.ModelNumber
		}
	}

	var contCID, prevRID, contToken string
	if len(p.Metadata) > 0 {
		contCID, _ = p.Metadata[0].(string)
	}
	if len(p.Metadata) > 1 {
		prevRID, _ = p.Metadata[1].(string)
	}
	if len(p.Metadata) >= 10 {
		contToken, _ = p.Metadata[9].(string)
	}

	preparedFiles := prepareWebChannelAttachments(p.Files)
	waaField8 := BuildWAAField8(SessionConfigParams{
		Language:        lang,
		ConfigUUID:      configUUID,
		Proof:           proofRes.Proof,
		Salt:            proofRes.Salt,
		CID:             contCID,
		ContextToken:    contToken,
		Turn:            p.Turn,
		ModelNumber:     modelNumber,
		ThinkingLevel:   thinkLvl,
		OmitThinking:    webChannelShouldOmitThinking(p.Model),
		Temporary:       p.Temporary,
		DisableTools:    p.DisableTools,
		PersonalContext: p.PersonalContext,
		Files:           preparedFiles,
	})
	cfgBytes := BuildWebChannelConfig(modelHash, lang, configUUID, waaField8)
	promptBytes := BuildWebChannelPromptWithFiles(sendPrompt, 1, preparedFiles)
	extHeaders := BuildWebChannelExtHeaders(p.Model, thinkLvl, lang, configUUID, clientUUID, p.BuildLabel, p.Timezone, time.Now())

	id := p.Identity
	extraCopy := make([][2]string, 0, len(p.Identity.Extra)+len(extHeaders))
	extraCopy = append(extraCopy, p.Identity.Extra...)
	extraCopy = append(extraCopy, extHeaders...)
	id.Extra = extraCopy

	wc := webchannel.NewClient(p.StealthClient, p.CookieHeader, id)
	sess, err := wc.OpenSession(ctx)
	if err != nil {
		return nil, err
	}
	defer sess.Close(ctx)

	if _, err := sess.Send(ctx, 0, cfgBytes); err != nil {
		return nil, err
	}

	noFrameTimeout := p.NoFrameTimeout
	if noFrameTimeout <= 0 {
		noFrameTimeout = defaultNoFrameTimeout
	}
	noFrameCtx, frameWatch := newPendingFrameWatchdog(ctx)
	defer frameWatch.Release()

	streamCtx, cancelStream := context.WithCancel(noFrameCtx)
	defer cancelStream()

	postStartedAt := time.Now()
	trace := newWCFrameTrace(postStartedAt)

	configAckCh := make(chan struct{})
	var (
		configAckOnce sync.Once
		sawConfigAck  atomic.Bool
		reopenCount   atomic.Int32
		emptyEOFCount atomic.Int32
	)
	markConfigAck := func() {
		configAckOnce.Do(func() {
			sawConfigAck.Store(true)
			close(configAckCh)
		})
	}

	var (
		mu                 sync.Mutex
		cid                string
		rid                string
		firstRCID          string
		contextToken       string
		answeredModelID    string
		answeredModelLabel string
		lastText           string
		lastThoughts       string
		lastActivity       string
		lastActionSig      string
		grounding          []GroundingSource
		failureReply       bool
		mediaToolActive    bool
		videoToolActive    bool
		asyncVideoCID      string
		asyncVideoRefCID   string
		sawGeneratedImage  bool
		sawGeneratedVideo  bool
		sawFinalVideoReply bool
		sawCandidate       bool
		sawDone            bool
		sawChannelClosed   bool
		frameCount         int
		firstFrameAt       time.Time
		lastFrameAt        time.Time
		graceOnce          sync.Once
		graceTimer         *time.Timer
		graceCancelled     atomic.Bool
		streamErr          error
		cbErr              error
	)
	defer func() {
		mu.Lock()
		t := graceTimer
		mu.Unlock()
		if t != nil {
			t.Stop()
		}
	}()

	processFrames := func(frames []webchannel.Frame) (stop bool, err error) {
		for _, f := range frames {
			for _, b64s := range f.Payload {
				if b64s == "noop" || b64s == "c" {
					trace.add(b64s + "@" + strconv.FormatInt(f.AID, 10))
					continue
				}
				if b64s == "stop" {
					trace.add("stop@" + strconv.FormatInt(f.AID, 10))
					mu.Lock()
					sawChannelClosed = true
					doneNow := sawDone
					mu.Unlock()
					if doneNow {
						return true, nil
					}
					continue
				}
				raw, derr := decodeBase64Payload(b64s)
				if derr != nil {
					trace.addUnparsed(f.AID, "badb64", nil)
					continue
				}
				if isWebChannelConfigAck(raw) {
					trace.add("ack@" + strconv.FormatInt(f.AID, 10))
					markConfigAck()
					continue
				}
				if isWebChannelStreamEnd(raw) {
					trace.add("end@" + strconv.FormatInt(f.AID, 10))
					mu.Lock()
					sawChannelClosed = true
					doneNow := sawDone
					mu.Unlock()
					if doneNow {
						return true, nil
					}
					continue
				}
				u, ok := ParseWebChannelPayload(raw)
				if !ok {
					trace.addUnparsed(f.AID, "unparsed", raw)
					continue
				}
				markConfigAck()
				if prevRID != "" && u.RID == prevRID {
					trace.add("prevRID@" + strconv.FormatInt(f.AID, 10))
					continue
				}

				var (
					parsed  *LineParseResult
					emitNow bool
				)
				mu.Lock()
				if u.CID != "" {
					cid = u.CID
				}
				if u.RID != "" {
					rid = u.RID
				}
				if firstRCID == "" && u.RCID != "" {
					firstRCID = u.RCID
				}
				if u.Token != "" {
					contextToken = u.Token
				}
				if u.AnsweredModelID != "" {
					answeredModelID = u.AnsweredModelID
				}
				if u.AnsweredModelLabel != "" {
					answeredModelLabel = u.AnsweredModelLabel
				}
				if u.FailureReply {
					failureReply = true
				}
				if u.MediaToolActive {
					mediaToolActive = true
				}
				if u.VideoToolActive {
					videoToolActive = true
				}
				if u.AsyncVideoRefCID != "" {
					asyncVideoRefCID = u.AsyncVideoRefCID
				}
				if u.AsyncVideoCID != "" {
					asyncVideoCID = u.AsyncVideoCID
				}
				if asyncVideoRefCID != "" && (videoToolActive || asyncVideoCID != "") {
					asyncVideoCID = asyncVideoRefCID
				}
				if len(u.GroundingSources) > 0 {
					grounding = MergeGroundingSources(grounding, u.GroundingSources)
				}

				resCID := cid
				resRID := rid
				resRCID := u.RCID
				if resRCID == "" {
					resRCID = firstRCID
				}
				resModelID := u.AnsweredModelID
				if resModelID == "" {
					resModelID = answeredModelID
				}
				resModelLabel := u.AnsweredModelLabel
				if resModelLabel == "" {
					resModelLabel = answeredModelLabel
				}
				if mediaToolActive {
					resModelID = ""
					resModelLabel = ""
				}

				hasMedia := len(u.GeneratedImages) > 0 || len(u.GeneratedVideos) > 0
				hasFrameData := u.RCID != "" || u.Text != "" || u.Thoughts != "" || u.Done || hasMedia || len(u.GroundingSources) > 0
				var candFrame Frame
				var progress bool
				if hasFrameData {
					rawText := u.Text
					keepCardLink := false
					if cardContentRe.MatchString(strings.TrimSpace(rawText)) {
						if strings.TrimSpace(u.CardFallbackText) != "" {
							rawText = u.CardFallbackText
						} else {
							keepCardLink = true
						}
					}
					if !keepCardLink && googleGenContentPlaceholderRe.MatchString(rawText) {
						rawText = strings.TrimSpace(googleGenContentPlaceholderRe.ReplaceAllString(rawText, ""))
					}
					cleanText, cleanThoughts := sanitizeCandidateTextAndThoughts(rawText, u.Thoughts, u.Done)
					if u.Done && cleanText == "" && lastText != "" {
						cleanText = lastText
					}
					if u.Done && cleanThoughts == "" && lastThoughts != "" {
						cleanThoughts = lastThoughts
					}
					candFrame = Frame{
						RCID:               resRCID,
						Text:               cleanText,
						Thoughts:           cleanThoughts,
						Done:               u.Done,
						AnsweredModelID:    resModelID,
						AnsweredModelLabel: resModelLabel,
						GeneratedImages:    u.GeneratedImages,
						GeneratedVideos:    u.GeneratedVideos,
						GroundingSources:   u.GroundingSources,
					}
					trimText := strings.TrimSpace(cleanText)
					trimThoughts := strings.TrimSpace(cleanThoughts)
					if u.Done || trimText != "" || trimThoughts != "" || hasMedia {
						sawCandidate = true
					}
					if len(u.GeneratedImages) > 0 {
						sawGeneratedImage = true
						progress = true
					}
					if len(u.GeneratedVideos) > 0 {
						sawGeneratedVideo = true
						progress = true
					}
					if u.Done && !isAsyncVideoPlaceholderText(cleanText) && !videoToolActive {
						sawFinalVideoReply = true
					}
					if trimText != "" && trimText != lastText {
						lastText = trimText
						progress = true
					}
					if trimThoughts != "" && trimThoughts != lastThoughts {
						lastThoughts = trimThoughts
						progress = true
					}
					if u.Done {
						sawDone = true
					}
					frameCount++
				}

				// Only real generation activity (text, thoughts, media, activity, or a
				// new tool/thinking Action card) resets the watchdog and starts the
				// generation window. Session receipts (CID/RID-only echoes like AID=3/4)
				// must never reset the watchdog or mask a stalled upstream turn.
				if act := strings.TrimSpace(u.Activity); act != "" && act != lastActivity {
					lastActivity = act
					progress = true
				}
				if actSig := webChannelActionSignature(u.Action); actSig != "" && actSig != lastActionSig {
					lastActionSig = actSig
					progress = true
				}

				switch {
				case u.Done:
					trace.add("done@" + strconv.FormatInt(f.AID, 10))
				case len(u.GeneratedImages) > 0 || len(u.GeneratedVideos) > 0:
					trace.add("media@" + strconv.FormatInt(f.AID, 10))
				case u.Text != "":
					trace.add("text@" + strconv.FormatInt(f.AID, 10))
				case u.Thoughts != "":
					trace.add("thought@" + strconv.FormatInt(f.AID, 10))
				case u.Action != nil || strings.TrimSpace(u.Activity) != "":
					trace.add("act@" + strconv.FormatInt(f.AID, 10))
				case u.Token != "":
					trace.add("tok@" + strconv.FormatInt(f.AID, 10))
				case u.FailureReply:
					trace.add("fail@" + strconv.FormatInt(f.AID, 10))
				case u.RID != "":
					trace.add("rid@" + strconv.FormatInt(f.AID, 10))
				case u.CID != "":
					trace.add("cid@" + strconv.FormatInt(f.AID, 10))
				default:
					trace.add("meta@" + strconv.FormatInt(f.AID, 10))
				}

				if sawDone {
					frameWatch.Disarm()
				} else if progress {
					frameWatch.Reset(noFrameTimeout)
				}

				if sawCandidate || progress || resModelID != "" || strings.TrimSpace(u.Activity) != "" {
					nowFrame := time.Now()
					if firstFrameAt.IsZero() {
						firstFrameAt = nowFrame
					}
					if progress || sawDone || sawCandidate {
						lastFrameAt = nowFrame
					}
				}

				parsed = &LineParseResult{
					CID:                resCID,
					RID:                resRID,
					ContextToken:       u.Token,
					AnsweredModelID:    resModelID,
					AnsweredModelLabel: resModelLabel,
					AsyncVideoCID:      u.AsyncVideoCID,
					AsyncVideoStatus:   u.AsyncVideoStatus,
					VideoToolActive:    u.VideoToolActive,
					AsyncVideoRefCID:   u.AsyncVideoRefCID,
					MediaToolActive:    u.MediaToolActive || hasMedia,
					Activity:           u.Activity,
					Action:             u.Action,
					FailureReply:       u.FailureReply,
					GroundingSources:   u.GroundingSources,
				}
				if hasFrameData {
					parsed.Frames = []Frame{candFrame}
				}
				emitNow = len(parsed.Frames) > 0 || parsed.AnsweredModelID != "" || parsed.Activity != "" || parsed.Action != nil || parsed.FailureReply || parsed.CID != "" || parsed.RID != "" || parsed.ContextToken != "" || parsed.MediaToolActive || len(parsed.GroundingSources) > 0
				doneWithToken := sawDone && contextToken != ""
				doneWaitingToken := sawDone && contextToken == ""
				mu.Unlock()

				if emitNow && onFrame != nil {
					if ferr := onFrame(parsed); ferr != nil {
						if errors.Is(ferr, transport.ErrStopStreaming) {
							return true, nil
						}
						return true, ferr
					}
				}
				if doneWithToken {
					return true, nil
				}
				if doneWaitingToken {
					graceOnce.Do(func() {
						mu.Lock()
						graceTimer = time.AfterFunc(webChannelPostDoneGrace, func() {
							graceCancelled.Store(true)
							cancelStream()
						})
						mu.Unlock()
					})
				}
			}
		}
		return false, nil
	}

	streamDone := make(chan struct{})
	go func() {
		defer close(streamDone)
		var (
			armedWatchdog bool
			reopens       int
			emptyEOFs     int
		)
		for {
			aidBefore := sess.LastAID()
			stopped := false
			err := sess.StreamWithHeaders(streamCtx, func(status int) {
				if status == 200 && !armedWatchdog {
					armedWatchdog = true
					frameWatch.Arm(noFrameTimeout)
				}
			}, func(frames []webchannel.Frame) bool {
				stop, perr := processFrames(frames)
				if perr != nil {
					mu.Lock()
					cbErr = perr
					mu.Unlock()
					stopped = true
					return true
				}
				if stop {
					stopped = true
					return true
				}
				return false
			})
			if err != nil {
				mu.Lock()
				streamErr = err
				mu.Unlock()
				break
			}

			mu.Lock()
			finished := stopped || sawDone || sawChannelClosed || cbErr != nil
			mu.Unlock()
			if finished || streamCtx.Err() != nil {
				break
			}

			// Google's WebChannel server closes each backward long-poll GET after
			// ~45-47s with a clean HTTP 200 EOF while a long turn is still running.
			// Reopen with the updated AID unless the channel stopped advancing.
			if sess.LastAID() <= aidBefore {
				emptyEOFs++
				emptyEOFCount.Add(1)
				trace.add(fmt.Sprintf("emptyEOF#%d@%d", emptyEOFs, sess.LastAID()))
				if emptyEOFs >= webChannelMaxEmptyEOFs {
					break
				}
				select {
				case <-streamCtx.Done():
					return
				case <-time.After(webChannelEmptyEOFBackoff):
				}
			} else {
				emptyEOFs = 0
			}

			reopens++
			reopenCount.Add(1)
			trace.add(fmt.Sprintf("reopen#%d@%d", reopens, sess.LastAID()))
			if reopens > webChannelMaxStreamReopens {
				break
			}
		}
	}()

	// Match Chrome's WebChannel handshake ordering: open the backward stream right
	// after ofs=0 and wait for the config ACK frame ([[2,["CgA="]]], AID>=2)
	// before posting ofs=1, with a bounded fallback timeout for silent/mock servers.
	select {
	case <-configAckCh:
	case <-streamDone:
	case <-noFrameCtx.Done():
	case <-time.After(webChannelConfigAckWait):
	}

	if sendErr := func() error {
		mu.Lock()
		alreadyEnded := false
		if cbErr != nil {
			alreadyEnded = true
		}
		mu.Unlock()
		if alreadyEnded {
			return nil
		}
		_, err := sess.Send(noFrameCtx, 1, promptBytes)
		return err
	}(); sendErr != nil {
		// If the stream already errored with a non-cancellation error or the
		// watchdog fired, prefer reporting that; otherwise don't let our own
		// cancelStream() mask sendErr with a synthetic client_cancelled.
		cancelStream()
		<-streamDone
		mu.Lock()
		sErr := streamErr
		cErr := cbErr
		mu.Unlock()
		if cErr != nil {
			return nil, cErr
		}
		if frameWatch.Expired() && ctx.Err() == nil {
			mu.Lock()
			cand := sawCandidate
			mu.Unlock()
			log.Printf("[webchannel] stream stalled during send (cont=%v ack=%v aid=%d reopens=%d emptyEOFs=%d cand=%v timeout=%v trace=[%s])",
				contCID != "", sawConfigAck.Load(), sess.LastAID(), reopenCount.Load(), emptyEOFCount.Load(), cand, noFrameTimeout, trace.summary())
			if !cand {
				return nil, noFrameStallError(noFrameTimeout, nil)
			}
			return nil, transport.NewUpstreamError("upstream stream interrupted after receiving frames", 502, "incomplete_upstream_response", nil, sendErr)
		}
		if sErr != nil && !graceCancelled.Load() && !(ctx.Err() == nil && isCancellationErr(sErr)) {
			return nil, sErr
		}
		return nil, sendErr
	}

	<-streamDone

	mu.Lock()
	sErr := streamErr
	cErr := cbErr
	cand := sawCandidate
	curText := lastText
	curToken := contextToken
	curCID := cid
	curRID := rid
	mu.Unlock()

	if cErr != nil {
		return nil, cErr
	}
	if sErr != nil {
		if graceCancelled.Load() {
			sErr = nil
		} else if frameWatch.Expired() && ctx.Err() == nil {
			log.Printf("[webchannel] stream stalled (cont=%v ack=%v aid=%d reopens=%d emptyEOFs=%d cand=%v timeout=%v trace=[%s])",
				contCID != "", sawConfigAck.Load(), sess.LastAID(), reopenCount.Load(), emptyEOFCount.Load(), cand, noFrameTimeout, trace.summary())
			if !cand {
				return nil, noFrameStallError(noFrameTimeout, nil)
			}
			return nil, transport.NewUpstreamError("upstream stream interrupted after receiving frames", 502, "incomplete_upstream_response", nil, sErr)
		} else {
			return nil, sErr
		}
	}
	if !cand && frameWatch.Expired() && ctx.Err() == nil {
		log.Printf("[webchannel] stream expired without candidate (cont=%v ack=%v aid=%d reopens=%d emptyEOFs=%d timeout=%v trace=[%s])",
			contCID != "", sawConfigAck.Load(), sess.LastAID(), reopenCount.Load(), emptyEOFCount.Load(), noFrameTimeout, trace.summary())
		return nil, noFrameStallError(noFrameTimeout, nil)
	}
	frameWatch.Disarm()
	mu.Lock()
	incompleteEnded := !sawDone && (reopenCount.Load() > 0 || emptyEOFCount.Load() > 0)
	closedSnap := sawChannelClosed
	firstFrameSnap := firstFrameAt
	mu.Unlock()
	if incompleteEnded {
		log.Printf("[webchannel] stream ended without done (cont=%v ack=%v aid=%d reopens=%d emptyEOFs=%d cand=%v closed=%v elapsed=%v trace=[%s])",
			contCID != "", sawConfigAck.Load(), sess.LastAID(), reopenCount.Load(), emptyEOFCount.Load(), cand, closedSnap, time.Since(postStartedAt).Round(time.Millisecond), trace.summary())
	} else if trace.unparsedCount() > 0 || (!firstFrameSnap.IsZero() && firstFrameSnap.Sub(postStartedAt) >= webChannelSlowFirstFrameLog) {
		firstWait := time.Duration(0)
		if !firstFrameSnap.IsZero() {
			firstWait = firstFrameSnap.Sub(postStartedAt).Round(time.Millisecond)
		}
		log.Printf("[webchannel] diagnostic trace (cont=%v ack=%v aid=%d reopens=%d unparsed=%d firstFrame=%v elapsed=%v trace=[%s])",
			contCID != "", sawConfigAck.Load(), sess.LastAID(), reopenCount.Load(), trace.unparsedCount(), firstWait, time.Since(postStartedAt).Round(time.Millisecond), trace.summary())
	}

	// Continuation turns may finish the replayed stream before the new turn's
	// backward frames arrive; poll briefly if no content has arrived yet.
	mu.Lock()
	hasContent := lastText != "" || sawGeneratedImage || sawGeneratedVideo
	chanClosed := sawChannelClosed
	mu.Unlock()
	if !hasContent && !chanClosed && contCID != "" && ctx.Err() == nil {
		for i := 0; i < 4; i++ {
			mu.Lock()
			hasContent = lastText != "" || sawGeneratedImage || sawGeneratedVideo
			chanClosed = sawChannelClosed
			mu.Unlock()
			if hasContent || chanClosed {
				break
			}
			pCtx, pCancel := context.WithTimeout(ctx, webChannelPollTimeout)
			frames, pErr := sess.Poll(pCtx)
			pCancel()
			if pErr != nil || len(frames) == 0 {
				break
			}
			if _, perr := processFrames(frames); perr != nil {
				return nil, perr
			}
		}
	}

	// If ContextToken (f26) has not arrived yet after completion, run up to 2 short Polls to capture it.
	mu.Lock()
	hasContent = lastText != "" || sawGeneratedImage || sawGeneratedVideo
	curToken = contextToken
	done := sawDone
	chanClosed = sawChannelClosed
	mu.Unlock()
	if done && hasContent && curToken == "" && !chanClosed && ctx.Err() == nil {
		for i := 0; i < 2; i++ {
			mu.Lock()
			hasTok := contextToken != ""
			chanClosed = sawChannelClosed
			mu.Unlock()
			if hasTok || chanClosed {
				break
			}
			pCtx, pCancel := context.WithTimeout(ctx, webChannelPollTimeout)
			frames, pErr := sess.Poll(pCtx)
			pCancel()
			if pErr != nil || len(frames) == 0 {
				break
			}
			if _, perr := processFrames(frames); perr != nil {
				return nil, perr
			}
		}
	}

	mu.Lock()
	curText = lastText
	curFailure := failureReply
	curCID = cid
	curRID = rid
	curFrames := frameCount
	curFirstAt := firstFrameAt
	curLastAt := lastFrameAt
	curGrounding := append([]GroundingSource(nil), grounding...)
	sawImg := sawGeneratedImage
	sawVid := sawGeneratedVideo
	_ = sawFinalVideoReply
	_ = asyncVideoCID
	mu.Unlock()

	if (curText != "" || sawImg || sawVid) && !curFailure && GeminiErrorReply(curText) == "" && ctx.Err() == nil {
		ackCtx, ackCancel := context.WithTimeout(ctx, 5*time.Second)
		_ = sess.Ack(ackCtx, BuildWebChannelAck())
		ackCancel()
	}

	firstFrameMs := int64(-1)
	var genWindowMs int64
	if !curFirstAt.IsZero() {
		firstFrameMs = curFirstAt.Sub(postStartedAt).Milliseconds()
		if !curLastAt.IsZero() && curLastAt.After(curFirstAt) {
			genWindowMs = curLastAt.Sub(curFirstAt).Milliseconds()
		}
	}

	return &StreamResponse{
		Status:           200,
		Empty:            curFrames == 0 && curText == "" && !sawImg && !sawVid,
		CID:              curCID,
		RID:              curRID,
		Body:             curText,
		GroundingSources: curGrounding,
		FirstFrameMs:     firstFrameMs,
		GenWindowMs:      genWindowMs,
		FrameCount:       curFrames,
	}, nil
}

func decodeBase64Payload(s string) ([]byte, error) {
	if raw, err := base64.StdEncoding.DecodeString(s); err == nil {
		return raw, nil
	}
	return base64.RawStdEncoding.DecodeString(s)
}

// isWebChannelConfigAck reports whether raw is the canonical WebChannel
// processSession config-ready ACK frame (field 1 empty bytes, base64 "CgA=").
func isWebChannelConfigAck(raw []byte) bool {
	return len(raw) == 2 && raw[0] == 0x0a && raw[1] == 0x00
}

// isWebChannelStreamEnd reports whether raw is the canonical WebChannel
// processSession stream-end protobuf sentinel (field 4 empty bytes, base64 "IgA=").
func isWebChannelStreamEnd(raw []byte) bool {
	return len(raw) == 2 && raw[0] == 0x22 && raw[1] == 0x00
}

func isCancellationErr(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) {
		return true
	}
	var ue *transport.UpstreamError
	return errors.As(err, &ue) && ue.Code == "client_cancelled"
}
