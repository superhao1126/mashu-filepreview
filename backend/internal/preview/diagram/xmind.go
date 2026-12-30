package diagram

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"file-preview/backend/internal/preview/common"
	"file-preview/backend/internal/preview/safehtml"
)

const (
	MindmapProfile          = "mindmap-v1"
	maxXMindEntries         = 2_000
	maxXMindUncompressed    = 64 << 20
	maxXMindContentBytes    = 16 << 20
	maxXMindSheets          = 50
	maxXMindTopics          = 10_000
	maxXMindTopicDepth      = 64
	maxXMindArtifactBytes   = 8 << 20
)

type mindmapDocument struct {
	Format string         `json:"format"`
	Sheets []mindmapSheet `json:"sheets"`
}

type mindmapSheet struct {
	ID    string        `json:"id,omitempty"`
	Title string        `json:"title"`
	Root  *mindmapTopic `json:"root"`
}

type mindmapTopic struct {
	ID       string          `json:"id,omitempty"`
	Title    string          `json:"title"`
	Notes    string          `json:"notes,omitempty"`
	Labels   []string        `json:"labels,omitempty"`
	Href     string          `json:"href,omitempty"`
	Detached bool            `json:"detached,omitempty"`
	Children []*mindmapTopic `json:"children,omitempty"`
}

// --- XMind ZEN (content.json) structures ---

type xmindJSONSheet struct {
	ID        string          `json:"id"`
	Title     string          `json:"title"`
	RootTopic *xmindJSONTopic `json:"rootTopic"`
}

type xmindJSONTopic struct {
	ID     string   `json:"id"`
	Title  string   `json:"title"`
	Href   string   `json:"href"`
	Labels []string `json:"labels"`
	Notes  *struct {
		Plain *struct {
			Content string `json:"content"`
		} `json:"plain"`
	} `json:"notes"`
	Children *struct {
		Attached []*xmindJSONTopic `json:"attached"`
		Detached []*xmindJSONTopic `json:"detached"`
		Summary  []*xmindJSONTopic `json:"summary"`
	} `json:"children"`
}

// --- XMind 8 Legacy (content.xml) structures ---

type xmindXMLContent struct {
	Sheets []xmindXMLSheet `xml:"sheet"`
}

type xmindXMLSheet struct {
	ID    string         `xml:"id,attr"`
	Title string         `xml:"title"`
	Topic *xmindXMLTopic `xml:"topic"`
}

type xmindXMLTopic struct {
	ID       string `xml:"id,attr"`
	Href     string `xml:"href,attr"`
	Title    string `xml:"title"`
	Notes    struct {
		Plain string `xml:"plain"`
	} `xml:"notes"`
	Labels struct {
		Items []string `xml:"label"`
	} `xml:"labels"`
	Children struct {
		Groups []struct {
			Type   string           `xml:"type,attr"`
			Topics []*xmindXMLTopic `xml:"topic"`
		} `xml:"topics"`
	} `xml:"children"`
}

func RenderXMind(ctx context.Context, input *os.File, output io.Writer, maxArtifact int64) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	info, err := input.Stat()
	if err != nil {
		return 0, err
	}
	pkg, err := safehtml.OpenSafeZIPPackage(input, info.Size(), maxXMindEntries, maxXMindUncompressed)
	if err != nil {
		return 0, err
	}

	var doc mindmapDocument
	doc.Format = "xmind"

	if rawJSON, err := pkg.ReadFile("content.json", maxXMindContentBytes); err == nil {
		sheets, err := parseXMindJSON(rawJSON)
		if err != nil {
			return 0, err
		}
		doc.Sheets = sheets
	} else if rawXML, err := pkg.ReadFile("content.xml", maxXMindContentBytes); err == nil {
		sheets, err := parseXMindXML(rawXML)
		if err != nil {
			return 0, err
		}
		doc.Sheets = sheets
	} else {
		return 0, errors.New("missing XMind content.json or content.xml")
	}

	if len(doc.Sheets) == 0 {
		return 0, errors.New("XMind workbook has no sheets")
	}

	limit := min(maxArtifact, int64(maxXMindArtifactBytes))
	writer := &common.BoundedWriter{W: output, Remaining: limit}
	if err := json.NewEncoder(writer).Encode(doc); err != nil {
		return 0, err
	}
	return limit - writer.Remaining, nil
}

func parseXMindJSON(raw []byte) ([]mindmapSheet, error) {
	var rawSheets []xmindJSONSheet
	if err := json.Unmarshal(raw, &rawSheets); err != nil {
		// Some XMind variants wrap a single sheet object instead of an array.
		var single xmindJSONSheet
		if err2 := json.Unmarshal(raw, &single); err2 != nil || single.RootTopic == nil {
			return nil, fmt.Errorf("invalid XMind content.json: %w", err)
		}
		rawSheets = []xmindJSONSheet{single}
	}
	if len(rawSheets) == 0 || len(rawSheets) > maxXMindSheets {
		return nil, errors.New("invalid XMind sheet count")
	}
	count := 0
	sheets := make([]mindmapSheet, 0, len(rawSheets))
	for i, s := range rawSheets {
		if s.RootTopic == nil {
			continue
		}
		root, err := convertXMindJSONTopic(s.RootTopic, false, 0, &count)
		if err != nil {
			return nil, err
		}
		title := strings.TrimSpace(safehtml.SanitizeText(s.Title))
		if title == "" {
			title = root.Title
		}
		if title == "" {
			title = fmt.Sprintf("画布 %d", i+1)
		}
		sheets = append(sheets, mindmapSheet{
			ID:    safehtml.TruncateSafeString(s.ID, 64),
			Title: safehtml.TruncateSafeString(title, 200),
			Root:  root,
		})
	}
	return sheets, nil
}

func convertXMindJSONTopic(src *xmindJSONTopic, detached bool, depth int, count *int) (*mindmapTopic, error) {
	if depth > maxXMindTopicDepth {
		return nil, errors.New("XMind topic nesting too deep")
	}
	*count++
	if *count > maxXMindTopics {
		return nil, common.ErrUploadTooLarge
	}
	node := &mindmapTopic{
		ID:       safehtml.TruncateSafeString(src.ID, 64),
		Title:    safehtml.TruncateSafeString(src.Title, 1000),
		Href:     safehtml.SanitizeExternalHref(src.Href),
		Detached: detached,
	}
	if node.Title == "" {
		node.Title = "(无标题)"
	}
	if src.Notes != nil && src.Notes.Plain != nil {
		node.Notes = safehtml.TruncateSafeString(src.Notes.Plain.Content, 4000)
	}
	for _, lbl := range src.Labels {
		if clean := safehtml.TruncateSafeString(lbl, 100); clean != "" && len(node.Labels) < 20 {
			node.Labels = append(node.Labels, clean)
		}
	}
	if src.Children != nil {
		for _, child := range src.Children.Attached {
			if child == nil {
				continue
			}
			c, err := convertXMindJSONTopic(child, false, depth+1, count)
			if err != nil {
				return nil, err
			}
			node.Children = append(node.Children, c)
		}
		for _, child := range src.Children.Detached {
			if child == nil {
				continue
			}
			c, err := convertXMindJSONTopic(child, true, depth+1, count)
			if err != nil {
				return nil, err
			}
			node.Children = append(node.Children, c)
		}
	}
	return node, nil
}

func parseXMindXML(raw []byte) ([]mindmapSheet, error) {
	if err := safehtml.CheckSafeXML(raw, false, 128); err != nil {
		return nil, fmt.Errorf("invalid XMind content.xml: %w", err)
	}
	var content xmindXMLContent
	if err := xml.Unmarshal(raw, &content); err != nil {
		return nil, fmt.Errorf("parse XMind content.xml: %w", err)
	}
	if len(content.Sheets) == 0 || len(content.Sheets) > maxXMindSheets {
		return nil, errors.New("invalid XMind XML sheet count")
	}
	count := 0
	sheets := make([]mindmapSheet, 0, len(content.Sheets))
	for i, s := range content.Sheets {
		if s.Topic == nil {
			continue
		}
		root, err := convertXMindXMLTopic(s.Topic, false, 0, &count)
		if err != nil {
			return nil, err
		}
		title := strings.TrimSpace(safehtml.SanitizeText(s.Title))
		if title == "" {
			title = root.Title
		}
		if title == "" {
			title = fmt.Sprintf("画布 %d", i+1)
		}
		sheets = append(sheets, mindmapSheet{
			ID:    safehtml.TruncateSafeString(s.ID, 64),
			Title: safehtml.TruncateSafeString(title, 200),
			Root:  root,
		})
	}
	return sheets, nil
}

func convertXMindXMLTopic(src *xmindXMLTopic, detached bool, depth int, count *int) (*mindmapTopic, error) {
	if depth > maxXMindTopicDepth {
		return nil, errors.New("XMind XML topic nesting too deep")
	}
	*count++
	if *count > maxXMindTopics {
		return nil, common.ErrUploadTooLarge
	}
	node := &mindmapTopic{
		ID:       safehtml.TruncateSafeString(src.ID, 64),
		Title:    safehtml.TruncateSafeString(src.Title, 1000),
		Notes:    safehtml.TruncateSafeString(src.Notes.Plain, 4000),
		Href:     safehtml.SanitizeExternalHref(src.Href),
		Detached: detached,
	}
	if node.Title == "" {
		node.Title = "(无标题)"
	}
	for _, lbl := range src.Labels.Items {
		if clean := safehtml.TruncateSafeString(lbl, 100); clean != "" && len(node.Labels) < 20 {
			node.Labels = append(node.Labels, clean)
		}
	}
	for _, grp := range src.Children.Groups {
		isDetached := strings.EqualFold(grp.Type, "detached")
		for _, child := range grp.Topics {
			if child == nil {
				continue
			}
			c, err := convertXMindXMLTopic(child, isDetached, depth+1, count)
			if err != nil {
				return nil, err
			}
			node.Children = append(node.Children, c)
		}
	}
	return node, nil
}
