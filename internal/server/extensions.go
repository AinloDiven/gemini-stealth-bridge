package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/azrinaldi/gemini-stealth-bridge/internal/gemini"
	"github.com/azrinaldi/gemini-stealth-bridge/internal/transport"
)

type mediaModeContextKey struct{}

func parseMediaMode(r *http.Request) (string, error) {
	if r == nil {
		return "markdown", nil
	}
	switch strings.ToLower(strings.TrimSpace(r.Header.Get("X-GSB-Media-Mode"))) {
	case "", "markdown":
		return "markdown", nil
	case "structured":
		return "structured", nil
	default:
		return "", transport.NewUpstreamError("invalid X-GSB-Media-Mode header: expected markdown or structured", 400, "invalid_request_error", nil, nil)
	}
}

func withMediaMode(ctx context.Context, mode string) context.Context {
	if mode == "" || mode == "markdown" {
		return ctx
	}
	return context.WithValue(ctx, mediaModeContextKey{}, mode)
}

func isStructuredMediaMode(ctx context.Context) bool {
	v, _ := ctx.Value(mediaModeContextKey{}).(string)
	return v == "structured"
}

func appendMediaMarkdown(text string, images []gemini.GeneratedImage, videos []gemini.GeneratedVideo) string {
	var mdParts []string
	for _, img := range images {
		if img.URL == "" || strings.Contains(text, img.URL) {
			continue
		}
		alt := img.Title
		if alt == "" {
			alt = img.Alt
		}
		if alt == "" {
			alt = "Generated Image"
		}
		mdParts = append(mdParts, fmt.Sprintf("![%s](%s)\n\n[Download Image (%s)](%s)", alt, img.URL, alt, img.URL))
	}
	for _, vid := range videos {
		if vid.URL == "" || strings.Contains(text, vid.URL) {
			continue
		}
		title := vid.Title
		if title == "" {
			title = "Generated Video"
		}
		if vid.ThumbnailURL != "" {
			mdParts = append(mdParts, fmt.Sprintf("[![%s](%s)](%s)\n\n[Download Video (%s)](%s)", title, vid.ThumbnailURL, vid.URL, title, vid.URL))
		} else {
			mdParts = append(mdParts, fmt.Sprintf("[Download Video (%s)](%s)", title, vid.URL))
		}
	}
	if len(mdParts) == 0 {
		return text
	}
	joined := strings.Join(mdParts, "\n\n")
	if strings.TrimSpace(text) == "" {
		return joined
	}
	return strings.TrimSpace(text) + "\n\n" + joined
}

func stripToolLogoPlaceholder(s string) string {
	s = strings.ReplaceAll(s, "{tool_logo_placeholder}", "")
	s = strings.ReplaceAll(s, "{tool_name_placeholder}", "")
	return strings.TrimSpace(s)
}

func buildActionStatusPayload(action *gemini.ActionStatus) map[string]any {
	if action == nil {
		return nil
	}
	sourceType := "thinking_progress"
	phase := "thinking"
	progress := strings.TrimSpace(action.ThinkingTitle)
	if strings.Contains(progress, "{tool_logo_placeholder}") || strings.Contains(progress, "{tool_name_placeholder}") {
		progress = ""
	}
	toolProgress := strings.TrimSpace(action.ToolTitle)
	if toolProgress == "" {
		toolProgress = stripToolLogoPlaceholder(action.BranchTitle)
	}
	template := strings.TrimSpace(action.StatusTemplate)
	if strings.Contains(template, "{tool_name_placeholder}") {
		template = strings.TrimSpace(strings.ReplaceAll(template, "{tool_name_placeholder}", strings.TrimSpace(action.ToolTitle)))
	}
	plainTemplate := stripToolLogoPlaceholder(template)
	if !strings.Contains(template, "{tool_logo_placeholder}") {
		template = ""
	}
	mediaKind := ""
	switch action.ToolID {
	case "web_search", "google":
		sourceType = "web_search"
		phase = "searching"
		if progress == "" {
			if action.ToolID == "google" && strings.TrimSpace(action.BranchTitle) == "" && plainTemplate != "" {
				progress = plainTemplate
			} else {
				progress = toolProgress
			}
		}
	case "image_generation":
		sourceType = "tool_progress"
		phase = "generating_media"
		mediaKind = "image"
		if toolProgress != "" {
			progress = toolProgress
		}
	case "video_generation":
		sourceType = "tool_progress"
		phase = "generating_media"
		mediaKind = "video"
		if toolProgress != "" {
			progress = toolProgress
		}
	case "music_gen":
		sourceType = "tool_progress"
		phase = "generating_media"
		mediaKind = "audio"
		if toolProgress != "" {
			progress = toolProgress
		}
	default:
		if action.ToolID != "" && template != "" {
			sourceType = "tool_progress"
		}
		if progress == "" {
			sourceType = "tool_progress"
			progress = toolProgress
		}
	}
	if progress == "" && template == "" && phase != "generating_media" {
		return nil
	}
	out := map[string]any{
		"source_type": sourceType,
		"phase":       phase,
	}
	if progress != "" {
		out["progress_detail"] = progress
	}
	if action.ToolID != "" {
		out["provider"] = action.ToolID
	}
	if template != "" {
		out["status_template"] = template
	}
	if mediaKind != "" {
		out["media_kind"] = mediaKind
	}
	return out
}

func buildMediaExtensionItems(images []gemini.GeneratedImage, videos []gemini.GeneratedVideo, seen map[string]bool) []map[string]any {
	var items []map[string]any
	for _, img := range images {
		if img.URL == "" || seen[img.URL] {
			continue
		}
		seen[img.URL] = true
		item := map[string]any{"type": "image", "url": img.URL}
		if img.Title != "" {
			item["title"] = img.Title
		}
		if img.Alt != "" {
			item["alt"] = img.Alt
		}
		if img.Width > 0 {
			item["width"] = img.Width
		}
		if img.Height > 0 {
			item["height"] = img.Height
		}
		if img.IsGIF {
			item["is_gif"] = true
			item["mime_type"] = "image/gif"
		} else {
			item["mime_type"] = "image/jpeg"
		}
		items = append(items, item)
	}
	for _, vid := range videos {
		if vid.URL == "" || seen[vid.URL] {
			continue
		}
		seen[vid.URL] = true
		mimeType := vid.MimeType
		if mimeType == "" {
			mimeType = "video/mp4"
		}
		item := map[string]any{"type": "video", "url": vid.URL, "mime_type": mimeType}
		if vid.Title != "" {
			item["title"] = vid.Title
		}
		if vid.ThumbnailURL != "" {
			item["thumbnail_url"] = vid.ThumbnailURL
		}
		items = append(items, item)
	}
	return items
}

func buildEntityCardExtensionItems(cards []gemini.EntityCard) []map[string]any {
	if len(cards) == 0 {
		return nil
	}
	var items []map[string]any
	for _, c := range cards {
		if c.URL == "" && c.EntityID == "" && c.Title == "" {
			continue
		}
		item := map[string]any{}
		if c.EntityID != "" {
			item["entity_id"] = c.EntityID
		}
		if c.EntityType != "" {
			item["entity_type"] = c.EntityType
		}
		if c.Title != "" {
			item["title"] = c.Title
		}
		if c.URL != "" {
			item["url"] = c.URL
		}
		if c.Price != "" {
			item["price"] = c.Price
		}
		if c.Brand != "" {
			item["brand"] = c.Brand
		}
		if c.Merchant != "" {
			item["merchant"] = c.Merchant
		}
		if c.ThumbnailURL != "" {
			item["thumbnail_url"] = c.ThumbnailURL
		}
		items = append(items, item)
	}
	return items
}

func appendEntityCardMarkdown(text string, cards []gemini.EntityCard) string {
	var lines []string
	for _, c := range cards {
		if c.URL == "" || strings.Contains(text, c.URL) {
			continue
		}
		title := strings.TrimSpace(c.Title)
		if title == "" {
			title = strings.TrimSpace(c.Brand)
		}
		if title == "" {
			title = c.URL
		}
		var meta []string
		if c.Brand != "" && !strings.Contains(strings.ToLower(title), strings.ToLower(c.Brand)) {
			meta = append(meta, c.Brand)
		}
		if c.Price != "" {
			meta = append(meta, c.Price)
		}
		line := fmt.Sprintf("[%s](%s)", title, c.URL)
		if len(meta) > 0 {
			line += " (" + strings.Join(meta, " · ") + ")"
		}
		lines = append(lines, "- "+line)
	}
	if len(lines) == 0 {
		return text
	}
	block := strings.Join(lines, "\n")
	if strings.TrimSpace(text) == "" {
		return block
	}
	return strings.TrimRight(text, "\r\n") + "\n\n" + block
}

func marshalExtensionSSE(id, model string, created int64, field string, value any) []byte {
	payload := map[string]any{
		"id":                        id,
		"object":                    "chat.completion.chunk",
		"created":                   created,
		"model":                     model,
		"choices":                   []any{},
		"x_gemini_protocol_version": 3,
		field:                       value,
	}
	b, _ := json.Marshal(payload)
	out := make([]byte, 0, len(b)+8)
	out = append(out, "data: "...)
	out = append(out, b...)
	out = append(out, "\n\n"...)
	return out
}
