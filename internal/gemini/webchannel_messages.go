package gemini

import (
	"strings"

	"github.com/azrinaldi/gemini-stealth-bridge/internal/proto"
)

// WebChannelUpdate represents one decoded WebChannel processSession protobuf payload.
type WebChannelUpdate struct {
	Seq                uint64
	CID                string
	RID                string
	RCID               string
	Text               string
	CardFallbackText   string
	Thoughts           string
	Token              string
	Title              string
	Status             uint64
	Done               bool
	FailureReply       bool
	AnsweredModelID    string
	AnsweredModelLabel string
	Activity           string
	Action             *ActionStatus
	MediaToolActive    bool
	VideoToolActive    bool
	AsyncVideoCID      string
	AsyncVideoStatus   string
	AsyncVideoRefCID   string
	GeneratedImages    []GeneratedImage
	GeneratedVideos    []GeneratedVideo
	GroundingSources   []GroundingSource
	EntityCards        []EntityCard
}

// ParseWebChannelPayload decodes one base64-decoded processSession response frame.
func ParseWebChannelPayload(pb []byte) (WebChannelUpdate, bool) {
	var u WebChannelUpdate
	fields, err := proto.Decode(pb)
	if err != nil || len(fields) == 0 {
		return u, false
	}
	m2, ok, err := proto.SubMessage(fields, 2)
	if err != nil || !ok {
		return u, false
	}
	if f, ok := proto.Get(m2, 1); ok {
		u.Seq = f.Var
	}
	m7, ok, err := proto.SubMessage(m2, 7)
	if err != nil || !ok {
		return u, false
	}
	m1, ok, err := proto.SubMessage(m7, 1)
	if err != nil || !ok {
		return u, false
	}
	if f, ok := proto.Get(m1, 11); ok && len(f.Bytes) > 0 {
		u.Title = decodeTitleField(f.Bytes)
	}
	if f, ok := proto.Get(m1, 26); ok && len(f.Bytes) > 0 {
		if tok := string(f.Bytes); isValidContextToken(tok) {
			u.Token = tok
		}
	}
	if f, ok := proto.Get(m1, 15); ok && f.Var == 1 {
		u.Done = true
	}

	m4, ok, err := proto.SubMessage(m1, 4)
	if err != nil || !ok {
		return u, true
	}
	m44, ok, err := proto.SubMessage(m4, 4)
	if err != nil || !ok {
		return u, true
	}

	if ids, ok, err := proto.SubMessage(m44, 2); err == nil && ok {
		if c, ok := proto.Get(ids, 1); ok {
			u.CID = string(c.Bytes)
		}
		if r, ok := proto.Get(ids, 2); ok {
			u.RID = string(r.Bytes)
		}
	}
	if f, ok := proto.Get(m44, 11); ok && len(f.Bytes) > 0 {
		if title := decodeTitleField(f.Bytes); title != "" {
			u.Title = title
		}
	}
	if f, ok := proto.Get(m44, 26); ok && len(f.Bytes) > 0 {
		if tok := string(f.Bytes); isValidContextToken(tok) {
			u.Token = tok
		}
	}
	if f, ok := proto.Get(m44, 32); ok {
		if (f.Wire == proto.WireVarint && f.Var != 0) || (f.Wire == proto.WireBytes && len(f.Bytes) > 0) {
			u.FailureReply = true
		}
	}
	if f, ok := proto.Get(m44, 40); ok {
		if rawID := strings.TrimSpace(string(f.Bytes)); hex16Re.MatchString(rawID) {
			u.AnsweredModelID = rawID
		}
	}
	if f, ok := proto.Get(m44, 43); ok {
		if label := strings.TrimSpace(string(f.Bytes)); label != "" {
			u.AnsweredModelLabel = label
		}
	}

	if action, activity := parseWebChannelAction(m44); action != nil || activity != "" {
		u.Action = action
		u.Activity = activity
		if action != nil {
			switch action.ToolID {
			case "video_generation":
				u.VideoToolActive = true
				u.MediaToolActive = true
				if u.CID != "" {
					u.AsyncVideoCID = u.CID
				}
				if action.BranchTitle != "" {
					u.AsyncVideoStatus = action.BranchTitle
				} else if activity != "" {
					u.AsyncVideoStatus = activity
				}
			case "image_generation", "music_gen":
				u.MediaToolActive = true
			default:
				if strings.Contains(strings.ToLower(action.ToolTitle), "image") {
					u.MediaToolActive = true
				}
			}
		}
	}
	if asyncRef, ok, err := proto.SubMessage(m44, 46); err == nil && ok {
		if rf, ok := proto.Get(asyncRef, 1); ok {
			if refCID := strings.TrimSpace(string(rf.Bytes)); strings.HasPrefix(refCID, "c_") {
				u.AsyncVideoRefCID = refCID
				if u.AsyncVideoCID != "" {
					u.AsyncVideoCID = refCID
				}
			}
		}
	}

	if f5Fields, ok, err := proto.SubMessage(m44, 5); err == nil && ok {
		if rc, ok := proto.Get(f5Fields, 1); ok {
			u.RCID = string(rc.Bytes)
		}
		if b2, ok, err := proto.SubMessage(f5Fields, 2); err == nil && ok {
			if t, ok := proto.Get(b2, 1); ok {
				u.Text = string(t.Bytes)
			}
		}
		if b3, ok, err := proto.SubMessage(f5Fields, 3); err == nil && ok {
			u.GroundingSources = MergeGroundingSources(u.GroundingSources, parseWebChannelWebGrounding(b3))
		}
		if b9, ok, err := proto.SubMessage(f5Fields, 9); err == nil && ok {
			if st, ok := proto.Get(b9, 1); ok {
				u.Status = st.Var
				if st.Var == 2 {
					u.Done = true
				}
			}
		}
		if f13, ok, err := proto.SubMessage(f5Fields, 13); err == nil && ok {
			u.GeneratedImages = parseWebChannelGeneratedImages(f13)
			u.GeneratedVideos = parseWebChannelGeneratedVideos(f13)
			u.GroundingSources = MergeGroundingSources(u.GroundingSources, parseWebChannelFileCitations(f13))
			u.EntityCards = MergeEntityCards(u.EntityCards, parseWebChannelEntityCards(f13))
		}
		if f23, ok, err := proto.SubMessage(f5Fields, 23); err == nil && ok {
			if alt, ok := proto.Get(f23, 1); ok {
				u.CardFallbackText = string(alt.Bytes)
			}
		}
		if f38Sources := parseWebChannelSearchToolSources(f5Fields); len(f38Sources) > 0 {
			u.GroundingSources = MergeGroundingSources(u.GroundingSources, f38Sources)
		}
		if f38, ok, err := proto.SubMessage(f5Fields, 38); err == nil && ok {
			if t1, ok, err := proto.SubMessage(f38, 1); err == nil && ok {
				if th, ok := proto.Get(t1, 1); ok {
					u.Thoughts = string(th.Bytes)
				}
			}
		}
	}

	if len(u.GeneratedImages) > 0 || len(u.GeneratedVideos) > 0 {
		u.MediaToolActive = true
	}
	if u.MediaToolActive {
		u.AnsweredModelID = ""
		u.AnsweredModelLabel = ""
	}

	return u, true
}

func isValidContextToken(s string) bool {
	s = strings.TrimSpace(s)
	return s != "" && s != "response_committed"
}

func decodeTitleField(raw []byte) string {
	if sub, err := proto.Decode(raw); err == nil {
		if f1, ok := proto.Get(sub, 1); ok && f1.Wire == proto.WireBytes && len(f1.Bytes) > 0 {
			return strings.TrimSpace(string(f1.Bytes))
		}
	}
	return strings.TrimSpace(string(raw))
}

func parseWebChannelAction(m44 []proto.Field) (*ActionStatus, string) {
	primary, hasPrimary, err1 := proto.SubMessage(m44, 7)
	if err1 != nil {
		hasPrimary = false
	}
	mirror, hasMirror, err2 := proto.SubMessage(m44, 12)
	if err2 != nil {
		hasMirror = false
	}
	if !hasPrimary && !hasMirror {
		return nil, ""
	}

	out := &ActionStatus{}
	var plainActivity string

	inspectActionMsg := func(fields []proto.Field) {
		if len(fields) == 0 {
			return
		}
		if f1, ok := proto.Get(fields, 1); ok && len(f1.Bytes) > 0 {
			s := strings.TrimSpace(string(f1.Bytes))
			if strings.Contains(s, "{tool_logo_placeholder}") || strings.Contains(s, "{tool_name_placeholder}") {
				if out.StatusTemplate == "" {
					out.StatusTemplate = s
				}
			} else if plainActivity == "" && s != "" {
				plainActivity = s
			}
		}
		if f2, ok, err := proto.SubMessage(fields, 2); err == nil && ok {
			if tid, ok := proto.Get(f2, 1); ok && out.ToolID == "" {
				out.ToolID = strings.TrimSpace(string(tid.Bytes))
			}
			if out.ToolID == "data_analysis_tool" && isWebChannelImageGenerationTool(f2) {
				out.ToolID = "image_generation"
			}
			if meta, ok, err := proto.SubMessage(f2, 2); err == nil && ok {
				if title, ok := proto.Get(meta, 3); ok && out.ToolTitle == "" {
					out.ToolTitle = strings.TrimSpace(string(title.Bytes))
				}
				if tmpl, ok := proto.Get(meta, 6); ok && out.StatusTemplate == "" {
					out.StatusTemplate = strings.TrimSpace(string(tmpl.Bytes))
				}
			}
		}
		if f6, ok, err := proto.SubMessage(fields, 6); err == nil && ok {
			if th, ok := proto.Get(f6, 1); ok && out.ThinkingTitle == "" {
				out.ThinkingTitle = strings.TrimSpace(string(th.Bytes))
			}
		}
		if f13, ok, err := proto.SubMessage(fields, 13); err == nil && ok {
			if f13_6, ok, err := proto.SubMessage(f13, 6); err == nil && ok {
				if th, ok := proto.Get(f13_6, 1); ok && out.ThinkingTitle == "" {
					out.ThinkingTitle = strings.TrimSpace(string(th.Bytes))
				}
			}
			if out.BranchTitle == "" {
				for _, num := range []int{9, 10, 4} {
					if bf, ok := proto.Get(f13, num); ok {
						if s := strings.TrimSpace(string(bf.Bytes)); s != "" {
							out.BranchTitle = s
							break
						}
					}
				}
			}
			if out.BranchTitle == "" {
				if f13_3, ok, err := proto.SubMessage(f13, 3); err == nil && ok {
					if bf, ok := proto.Get(f13_3, 3); ok {
						out.BranchTitle = strings.TrimSpace(string(bf.Bytes))
					}
				}
			}
		}
	}

	inspectActionMsg(primary)
	inspectActionMsg(mirror)

	if out.BranchTitle == "" && plainActivity != "" {
		out.BranchTitle = plainActivity
	}
	out.StatusTemplate = interpolateToolName(out.StatusTemplate, out.ToolTitle)
	out.BranchTitle = interpolateToolName(out.BranchTitle, out.ToolTitle)
	if strings.Contains(out.ThinkingTitle, "{tool_logo_placeholder}") || strings.Contains(out.ThinkingTitle, "{tool_name_placeholder}") {
		out.ThinkingTitle = ""
	}

	activity := plainActivity
	if activity == "" {
		if out.BranchTitle != "" {
			activity = out.BranchTitle
		} else if out.ThinkingTitle != "" {
			activity = out.ThinkingTitle
		} else if out.ToolTitle != "" {
			activity = out.ToolTitle
		}
	}

	if out.ThinkingTitle == "" && out.ToolID == "" && out.ToolTitle == "" && out.StatusTemplate == "" && out.BranchTitle == "" {
		return nil, activity
	}
	return out, activity
}

func isWebChannelImageGenerationTool(toolFields []proto.Field) bool {
	f4, ok, err := proto.SubMessage(toolFields, 4)
	if err != nil || !ok {
		return false
	}
	f42, ok, err := proto.SubMessage(f4, 2)
	if err != nil || !ok {
		return false
	}
	f428, ok, err := proto.SubMessage(f42, 8)
	if err != nil || !ok {
		return false
	}
	mode, ok := proto.Get(f428, 1)
	return ok && (mode.Var == 20 || mode.Var == 24)
}

func parseWebChannelWebGrounding(f3Fields []proto.Field) []GroundingSource {
	var out []GroundingSource
	for _, entryField := range proto.GetAll(f3Fields, 2) {
		if entryField.Wire != proto.WireBytes || len(entryField.Bytes) == 0 {
			continue
		}
		entry, err := proto.Decode(entryField.Bytes)
		if err != nil {
			continue
		}
		for _, srcField := range proto.GetAll(entry, 3) {
			if srcField.Wire != proto.WireBytes || len(srcField.Bytes) == 0 {
				continue
			}
			src, err := proto.Decode(srcField.Bytes)
			if err != nil {
				continue
			}
			uField, ok := proto.Get(src, 1)
			if !ok {
				continue
			}
			u := stripTextFragment(strings.TrimSpace(string(uField.Bytes)))
			if u == "" {
				continue
			}
			var title, snippet string
			if tf, ok := proto.Get(src, 2); ok {
				title = strings.TrimSpace(string(tf.Bytes))
			}
			if title == "" {
				if site, ok := proto.Get(src, 7); ok {
					title = strings.TrimSpace(string(site.Bytes))
				}
			}
			if sf, ok := proto.Get(src, 4); ok {
				snippet = string(sf.Bytes)
			}
			out = append(out, GroundingSource{URL: u, Title: title, Snippet: snippet})
		}
	}
	return out
}

func isStaticIconOrFaviconURL(raw string) bool {
	low := strings.ToLower(strings.TrimSpace(raw))
	if low == "" {
		return true
	}
	return strings.Contains(low, "gstatic.com") ||
		strings.Contains(low, "googleusercontent.com") ||
		strings.Contains(low, "favicon") ||
		strings.HasSuffix(low, ".ico") ||
		strings.HasSuffix(low, ".svg")
}

// parseWebChannelSearchToolSources extracts real web search URLs and titles
// from f5.f38.f2.f8 ("Searched the web" tool source cards). Google always emits
// these on Google Search turns even when post-hoc inline verification (f5.f3)
// is empty (for example on persona-styled summaries).
func parseWebChannelSearchToolSources(f5Fields []proto.Field) []GroundingSource {
	var out []GroundingSource
	for _, f38Field := range proto.GetAll(f5Fields, 38) {
		if f38Field.Wire != proto.WireBytes || len(f38Field.Bytes) == 0 {
			continue
		}
		f38, err := proto.Decode(f38Field.Bytes)
		if err != nil {
			continue
		}
		for _, toolCardField := range proto.GetAll(f38, 2) {
			if toolCardField.Wire != proto.WireBytes || len(toolCardField.Bytes) == 0 {
				continue
			}
			toolCard, err := proto.Decode(toolCardField.Bytes)
			if err != nil {
				continue
			}
			for _, srcField := range proto.GetAll(toolCard, 8) {
				if srcField.Wire != proto.WireBytes || len(srcField.Bytes) == 0 {
					continue
				}
				src, err := proto.Decode(srcField.Bytes)
				if err != nil {
					continue
				}
				uf, ok := proto.Get(src, 2)
				if !ok || uf.Wire != proto.WireBytes {
					continue
				}
				u := stripTextFragment(strings.TrimSpace(string(uf.Bytes)))
				if (!strings.HasPrefix(u, "https://") && !strings.HasPrefix(u, "http://")) || isStaticIconOrFaviconURL(u) {
					continue
				}
				var title string
				if tf, ok := proto.Get(src, 3); ok && tf.Wire == proto.WireBytes {
					title = strings.TrimSpace(string(tf.Bytes))
				}
				out = append(out, GroundingSource{URL: u, Title: title})
			}
		}
	}
	return out
}

func parseWebChannelFileCitations(f13Fields []proto.Field) []GroundingSource {
	var out []GroundingSource
	for _, citeField := range proto.GetAll(f13Fields, 44) {
		if citeField.Wire != proto.WireBytes || len(citeField.Bytes) == 0 {
			continue
		}
		entry, err := proto.Decode(citeField.Bytes)
		if err != nil {
			continue
		}
		markerWrap, ok, err := proto.SubMessage(entry, 1)
		if err != nil || !ok {
			continue
		}
		mf, ok := proto.Get(markerWrap, 1)
		if !ok {
			continue
		}
		ids := parseCiteIDs(string(mf.Bytes))
		if len(ids) == 0 {
			continue
		}
		srcFields := proto.GetAll(entry, 2)
		if len(srcFields) == 0 {
			continue
		}
		for idx, sf := range srcFields {
			if sf.Wire != proto.WireBytes || len(sf.Bytes) == 0 {
				continue
			}
			srcMsg, err := proto.Decode(sf.Bytes)
			if err != nil {
				continue
			}
			holder, ok, err := proto.SubMessage(srcMsg, 2)
			if err != nil || !ok {
				continue
			}
			var title, mimeType string
			if tf, ok := proto.Get(holder, 7); ok {
				title = strings.TrimSpace(string(tf.Bytes))
			}
			if meta, ok, err := proto.SubMessage(holder, 1); err == nil && ok {
				if title == "" {
					if fn, ok := proto.Get(meta, 3); ok {
						title = strings.TrimSpace(string(fn.Bytes))
					}
				}
				if mt, ok := proto.Get(meta, 12); ok {
					mimeType = strings.TrimSpace(string(mt.Bytes))
				}
			}
			if title == "" {
				continue
			}
			if len(srcFields) == len(ids) {
				out = append(out, GroundingSource{ID: ids[idx], Title: title, MimeType: mimeType})
				continue
			}
			for _, id := range ids {
				out = append(out, GroundingSource{ID: id, Title: title, MimeType: mimeType})
			}
		}
	}
	return out
}

func parseWebChannelGeneratedImages(f13Fields []proto.Field) []GeneratedImage {
	f8, ok, err := proto.SubMessage(f13Fields, 8)
	if err != nil || !ok {
		return nil
	}
	var images []GeneratedImage
	seen := make(map[string]bool)
	for _, itemField := range proto.GetAll(f8, 1) {
		if itemField.Wire != proto.WireBytes || len(itemField.Bytes) == 0 {
			continue
		}
		item, err := proto.Decode(itemField.Bytes)
		if err != nil {
			continue
		}
		sub1, ok, err := proto.SubMessage(item, 1)
		if err != nil || !ok {
			continue
		}
		imgMeta, ok, err := proto.SubMessage(sub1, 4)
		if err != nil || !ok {
			continue
		}
		uf, ok := proto.Get(imgMeta, 4)
		if !ok {
			continue
		}
		rawURL := strings.TrimSpace(string(uf.Bytes))
		if !googleUserContentRe.MatchString(rawURL) {
			continue
		}
		baseURL := imageSizeSuffixRe.ReplaceAllString(rawURL, "")
		fullURL := baseURL + "=s0-d"
		if seen[fullURL] {
			continue
		}
		seen[fullURL] = true

		var title, alt string
		var width, height int
		if fn, ok := proto.Get(imgMeta, 3); ok {
			title = strings.TrimSpace(string(fn.Bytes))
		}
		if dim, ok, err := proto.SubMessage(imgMeta, 16); err == nil && ok {
			if wf, ok := proto.Get(dim, 1); ok && wf.Var > 0 {
				width = int(wf.Var)
			}
			if hf, ok := proto.Get(dim, 2); ok && hf.Var > 0 {
				height = int(hf.Var)
			}
		}
		if extraMeta, ok, err := proto.SubMessage(item, 4); err == nil && ok {
			if tf, ok := proto.Get(extraMeta, 7); ok {
				if s := strings.TrimSpace(string(tf.Bytes)); s != "" {
					title = s
				}
			}
			if altWrap, ok, err := proto.SubMessage(extraMeta, 6); err == nil && ok {
				if af, ok := proto.Get(altWrap, 1); ok {
					alt = strings.TrimSpace(string(af.Bytes))
				}
			}
		}
		images = append(images, GeneratedImage{
			URL:           fullURL,
			DownloadURL:   fullURL,
			Title:         title,
			Alt:           alt,
			RevisedPrompt: alt,
			Width:         width,
			Height:        height,
			IsGIF:         strings.HasSuffix(strings.ToLower(baseURL), ".gif"),
		})
	}
	return images
}

func parseWebChannelGeneratedVideos(f13Fields []proto.Field) []GeneratedVideo {
	f60, ok, err := proto.SubMessage(f13Fields, 60)
	if err != nil || !ok {
		return nil
	}
	var videos []GeneratedVideo
	seen := make(map[string]bool)
	var walk func(fields []proto.Field, depth int)
	walk = func(fields []proto.Field, depth int) {
		if depth > 10 || len(fields) == 0 {
			return
		}
		var fname, mime string
		if f3, ok := proto.Get(fields, 3); ok && f3.Wire == proto.WireBytes {
			fname = strings.TrimSpace(string(f3.Bytes))
		}
		if f12, ok := proto.Get(fields, 12); ok && f12.Wire == proto.WireBytes {
			mime = strings.TrimSpace(string(f12.Bytes))
		}
		if urls, ok, err := proto.SubMessage(fields, 8); err == nil && ok && (strings.HasSuffix(strings.ToLower(fname), ".mp4") || strings.Contains(strings.ToLower(mime), "video/")) {
			var thumbURL, downloadURL, streamURL string
			if f1, ok := proto.Get(urls, 1); ok {
				thumbURL = strings.TrimSpace(string(f1.Bytes))
			}
			if f2, ok := proto.Get(urls, 2); ok {
				downloadURL = strings.TrimSpace(string(f2.Bytes))
			}
			if f3u, ok := proto.Get(urls, 3); ok {
				streamURL = strings.TrimSpace(string(f3u.Bytes))
			}
			if _, ok := mediaURL(downloadURL, nil); !ok {
				downloadURL = ""
			}
			if _, ok := mediaURL(streamURL, nil); !ok {
				streamURL = ""
			}
			if _, ok := mediaURL(thumbURL, nil); !ok {
				thumbURL = ""
			}
			primary := downloadURL
			if primary == "" {
				primary = streamURL
			}
			if primary != "" && !seen[primary] {
				seen[primary] = true
				if mime == "" {
					mime = "video/mp4"
				}
				if thumbURL != "" && googleUserContentRe.MatchString(thumbURL) {
					thumbURL = imageSizeSuffixRe.ReplaceAllString(thumbURL, "") + "=s1024"
				}
				videos = append(videos, GeneratedVideo{
					URL:          primary,
					StreamURL:    streamURL,
					ThumbnailURL: thumbURL,
					Title:        fname,
					MimeType:     mime,
				})
				return
			}
		}
		for _, f := range fields {
			if f.Wire != proto.WireBytes || len(f.Bytes) < 4 {
				continue
			}
			if sub, err := proto.Decode(f.Bytes); err == nil && len(sub) > 0 {
				walk(sub, depth+1)
			}
		}
	}
	walk(f60, 0)
	return videos
}
