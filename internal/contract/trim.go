package contract

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"image"
	_ "image/gif" // registers the GIF decoder for previews
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"golang.org/x/image/draw"
	_ "golang.org/x/image/webp" // registers the WebP decoder for screenshots
	"golang.org/x/net/html"

	"blockclaw/internal/provider"
)

// How images are made fit for a model to look at.
const (
	// maxImageSide is the longest side of an image after downscaling.
	maxImageSide = 1024
	// maxImagePixels bounds the images that are decoded at all: a small
	// file can claim a huge picture, and decoding it would take gigabytes.
	maxImagePixels = 50_000_000
	// jpegQuality is used when re-encoding photos and screenshots.
	jpegQuality = 80
)

// Trimmer makes tool results readable for the model: a web page becomes
// text and images are downscaled. Nothing is cut for its size: how much
// a task reads at once is the input guard's (Spill).
type Trimmer struct {
	// Redact removes secret values from text. The caller redacts a result
	// before trimming it; Trim runs Redact again on a web page it turned
	// into text, because decoding the page's character references can
	// bring back a value that was hidden in its encoded form. Nil leaves
	// the text as it is.
	Redact func(string) string
}

// Trim reduces a result to what is worth the model's attention: HTML
// becomes readable text and images are downscaled.
func (t Trimmer) Trim(result Result) Result {
	trimmed := result
	trimmed.Blocks = nil
	for _, block := range result.Blocks {
		switch block.Type {
		case provider.BlockText:
			text := t.trimText(block.Text)
			if text != "" {
				trimmed.Blocks = append(trimmed.Blocks, provider.Text(text))
			}
		case provider.BlockImage:
			trimmed.Blocks = append(trimmed.Blocks, downscale(block))
		}
	}
	return trimmed
}

func (t Trimmer) trimText(text string) string {
	text = strings.TrimSpace(text)
	if looksLikeHTML(text) {
		text = HTMLToText(text)
		if t.Redact != nil {
			text = t.Redact(text)
		}
	}
	return text
}

// Spill saves text whole in a file in dir and returns its beginning and
// the file's path, together at most limit bytes: how a result over the
// input guard, or over the room left in a model's context, is handed
// over. Bytes, the measure tokens are estimated in
// (provider.EstimateTokens), so what is shown fits.
func Spill(dir, text string, limit int) string {
	path, err := writeSpill(dir, text)
	note := func(shown int) string {
		if err != nil {
			return fmt.Sprintf("\n\n[The result is too big to read at once: %d of %d bytes shown; saving the rest failed: %v]", shown, len(text), err)
		}
		return fmt.Sprintf("\n\n[The result is too big to read at once: %d of %d bytes shown. The whole result is in %s; read it in pieces with the files tool.]",
			shown, len(text), path)
	}
	// The note takes its room first; a shorter head can only shorten it.
	head := cutAtCharacter(text, max(limit-len(note(len(text))), 0))
	return head + note(len(head))
}

func writeSpill(dir, text string) (string, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	// Named after what it holds: the same text gives the same file and
	// the same note, so a result read again reads the same.
	sum := sha256.Sum256([]byte(text))
	path := filepath.Join(dir, "result-"+hex.EncodeToString(sum[:8])+".txt")
	if _, err := os.Stat(path); err == nil {
		return path, nil
	}
	// Readable by all: results are read from instances too, where the
	// agent user has the same id but tools may differ.
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		return "", err
	}
	return path, nil
}

// cutAtCharacter returns at most limit bytes of text, never splitting a
// character.
func cutAtCharacter(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	cut := limit
	for cut > 0 && !utf8.RuneStart(text[cut]) {
		cut--
	}
	return text[:cut]
}

// looksLikeHTML reports whether a result is a web page rather than text.
func looksLikeHTML(text string) bool {
	start := strings.ToLower(text[:min(len(text), 300)])
	return strings.HasPrefix(start, "<!doctype html") || strings.HasPrefix(start, "<html") ||
		strings.Contains(start, "<head>") || strings.Contains(start, "<body")
}

// HTMLToText reduces a web page to readable text in a markdown-like form:
// headings, paragraphs, list items and links survive; scripts, styles and
// markup do not.
func HTMLToText(page string) string {
	root, err := html.Parse(strings.NewReader(page))
	if err != nil {
		return page
	}
	var out strings.Builder
	renderNode(&out, root)
	return collapseBlankLines(out.String())
}

// skippedElements never contain text worth reading.
var skippedElements = map[string]bool{
	"script": true, "style": true, "noscript": true, "template": true, "svg": true,
	"head": true, "iframe": true, "canvas": true,
}

// blockElements start on a line of their own.
var blockElements = map[string]bool{
	"p": true, "div": true, "section": true, "article": true, "header": true, "footer": true,
	"main": true, "nav": true, "aside": true, "table": true, "tr": true, "ul": true, "ol": true,
	"blockquote": true, "pre": true, "form": true, "figure": true, "br": true, "hr": true,
}

func renderNode(out *strings.Builder, node *html.Node) {
	switch node.Type {
	case html.TextNode:
		if text := strings.Join(strings.Fields(node.Data), " "); text != "" {
			if out.Len() > 0 && !strings.HasSuffix(out.String(), "\n") && !strings.HasSuffix(out.String(), " ") {
				out.WriteByte(' ')
			}
			out.WriteString(text)
		}
		return
	case html.ElementNode:
		if skippedElements[node.Data] {
			return
		}
	}

	name := node.Data
	switch {
	case node.Type != html.ElementNode:
	case len(name) == 2 && name[0] == 'h' && name[1] >= '1' && name[1] <= '6':
		out.WriteString("\n\n" + strings.Repeat("#", int(name[1]-'0')) + " ")
	case name == "li":
		out.WriteString("\n- ")
	case name == "td" || name == "th":
		out.WriteString(" | ")
	case blockElements[name]:
		out.WriteString("\n")
	}

	for child := node.FirstChild; child != nil; child = child.NextSibling {
		renderNode(out, child)
	}

	if node.Type != html.ElementNode {
		return
	}
	switch {
	case name == "a":
		if href := attribute(node, "href"); strings.HasPrefix(href, "http") {
			out.WriteString(" (" + href + ")")
		}
	case blockElements[name] || (len(name) == 2 && name[0] == 'h'):
		out.WriteString("\n")
	}
}

func attribute(node *html.Node, key string) string {
	for _, attr := range node.Attr {
		if attr.Key == key {
			return attr.Val
		}
	}
	return ""
}

// collapseBlankLines trims every line and leaves at most one empty line
// between paragraphs.
func collapseBlankLines(text string) string {
	var lines []string
	blank := true
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			if !blank {
				lines = append(lines, "")
			}
			blank = true
			continue
		}
		lines = append(lines, line)
		blank = false
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}

// downscale shrinks an image block so its longest side is at most
// maxImageSide. Screenshots and previews carry far more pixels than the
// model needs, and every pixel costs tokens. An image that cannot be
// decoded is replaced by a note rather than passed on blindly.
func downscale(block provider.Block) provider.Block {
	raw, err := base64.StdEncoding.DecodeString(block.Data)
	if err != nil {
		return provider.Text("[an image was left out: its data could not be decoded]")
	}
	config, _, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		return provider.Text("[an image was left out: its format is not supported]")
	}
	if config.Width <= 0 || config.Height <= 0 || int64(config.Width)*int64(config.Height) > maxImagePixels {
		return provider.Text(fmt.Sprintf("[an image was left out: at %d×%d pixels it is too large to look at; make a smaller preview]", config.Width, config.Height))
	}
	source, format, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return provider.Text("[an image was left out: its format is not supported]")
	}

	bounds := source.Bounds()
	width, height := bounds.Dx(), bounds.Dy()
	longest := max(width, height)
	if longest <= maxImageSide && (format == "png" || format == "jpeg") {
		return block
	}

	target := source
	if longest > maxImageSide {
		scale := float64(maxImageSide) / float64(longest)
		scaled := image.NewRGBA(image.Rect(0, 0, max(1, int(float64(width)*scale)), max(1, int(float64(height)*scale))))
		draw.CatmullRom.Scale(scaled, scaled.Bounds(), source, bounds, draw.Over, nil)
		target = scaled
	}

	var encoded bytes.Buffer
	mediaType := "image/jpeg"
	if format == "png" {
		// PNG keeps drawings and text sharp, which is what previews are.
		mediaType = "image/png"
		err = png.Encode(&encoded, target)
	} else {
		err = jpeg.Encode(&encoded, target, &jpeg.Options{Quality: jpegQuality})
	}
	if err != nil {
		return provider.Text("[an image was left out: it could not be re-encoded]")
	}
	return provider.Block{
		Type:      provider.BlockImage,
		MediaType: mediaType,
		Data:      base64.StdEncoding.EncodeToString(encoded.Bytes()),
	}
}
