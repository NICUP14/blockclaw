package contract

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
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

// Limits on what one tool result may put into the model's context.
const (
	// MaxResultChars is roughly four thousand tokens of text.
	MaxResultChars = 16000
	// headChars is how much of an oversized result is shown inline; the
	// rest is saved to a file the agent can read in pieces.
	headChars = 6000
	// defaultListItems caps a JSON list returned by a tool, and
	// defaultImages the images kept from one result, when the Trimmer
	// is not given its own (the kernel's settings, tools group).
	defaultListItems = 50
	defaultImages    = 4
	// maxImageSide is the longest side of an image after downscaling.
	maxImageSide = 1024
	// maxImagePixels bounds the images that are decoded at all: a small
	// file can claim a huge picture, and decoding it would take gigabytes.
	maxImagePixels = 50_000_000
	// jpegQuality is used when re-encoding photos and screenshots.
	jpegQuality = 80
)

// Trimmer keeps tool results small. Oversized text is saved to a file in
// the calling task's folder and replaced by its beginning plus the path.
type Trimmer struct {
	// SpillDir returns the folder for oversized results of the current
	// call, or "" when there is none (then the text is simply cut).
	SpillDir func() string
	// Redact removes secret values from text. The caller redacts a result
	// before trimming it; Trim runs Redact again on a web page it turned
	// into text, because decoding the page's character references can
	// bring back a value that was hidden in its encoded form. Nil leaves
	// the text as it is.
	Redact func(string) string
	// ListItems caps a JSON list in a result, and Images the images kept
	// from one result; zero means 50 and 4.
	ListItems int
	Images    int
}

func (t Trimmer) listItems() int {
	if t.ListItems > 0 {
		return t.ListItems
	}
	return defaultListItems
}

func (t Trimmer) images() int {
	if t.Images > 0 {
		return t.Images
	}
	return defaultImages
}

// Trim reduces a result to what is worth the model's attention: HTML
// becomes readable text, long lists are capped, big outputs go to a file,
// and images are downscaled.
func (t Trimmer) Trim(result Result) Result {
	trimmed := result
	trimmed.Blocks = nil
	images := 0
	for _, block := range result.Blocks {
		switch block.Type {
		case provider.BlockText:
			text := t.trimText(block.Text)
			if text != "" {
				trimmed.Blocks = append(trimmed.Blocks, provider.Text(text))
			}
		case provider.BlockImage:
			if images >= t.images() {
				continue
			}
			images++
			trimmed.Blocks = append(trimmed.Blocks, downscale(block))
		}
	}
	if dropped := countImages(result.Blocks) - images; dropped > 0 {
		trimmed.Blocks = append(trimmed.Blocks, provider.Text(fmt.Sprintf("[%d more images were left out]", dropped)))
	}
	return trimmed
}

func countImages(blocks []provider.Block) int {
	count := 0
	for _, block := range blocks {
		if block.Type == provider.BlockImage {
			count++
		}
	}
	return count
}

func (t Trimmer) trimText(text string) string {
	text = strings.TrimSpace(text)
	if looksLikeHTML(text) {
		text = HTMLToText(text)
		if t.Redact != nil {
			text = t.Redact(text)
		}
	}
	if capped, ok := capJSONList(text, t.listItems()); ok {
		text = capped
	}
	if utf8.RuneCountInString(text) <= MaxResultChars {
		return text
	}
	return t.spill(text)
}

// spill saves the whole text to a file and returns its beginning with a
// pointer to the rest.
func (t Trimmer) spill(text string) string {
	head := cutAtLine(text, headChars)
	shown, total := utf8.RuneCountInString(head), utf8.RuneCountInString(text)
	dir := ""
	if t.SpillDir != nil {
		dir = t.SpillDir()
	}
	if dir == "" {
		return head + fmt.Sprintf("\n\n[The result was cut: %d of %d characters shown.]", shown, total)
	}
	path, err := writeSpill(dir, text)
	if err != nil {
		return head + fmt.Sprintf("\n\n[The result was cut: %d of %d characters shown; saving the rest failed: %v]", shown, total, err)
	}
	return head + fmt.Sprintf("\n\n[The result was cut: %d of %d characters shown. The full result is in %s; read it in pieces with the files tool.]",
		shown, total, path)
}

func writeSpill(dir, text string) (string, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	file, err := os.CreateTemp(dir, "result-*.txt")
	if err != nil {
		return "", err
	}
	defer file.Close()
	if _, err := file.WriteString(text); err != nil {
		return "", err
	}
	// CreateTemp makes the file private; results are read from instances
	// too, where the agent user has the same id but tools may differ.
	if err := file.Chmod(0o644); err != nil {
		return "", err
	}
	return filepath.Clean(file.Name()), nil
}

// cutAtLine returns at most limit characters of text, ending at a line
// break when one is near. Characters, not bytes: the limit is the same for
// any script, and a cut never splits one.
func cutAtLine(text string, limit int) string {
	cut, count := len(text), 0
	for index := range text {
		if count == limit {
			cut = index
			break
		}
		count++
	}
	if cut == len(text) {
		return text
	}
	if newline := strings.LastIndexByte(text[:cut], '\n'); newline >= 0 && utf8.RuneCountInString(text[:newline]) > limit/2 {
		cut = newline
	}
	return text[:cut]
}

// capJSONList shortens a result that is a JSON array (or an object whose
// only large member is one) to its first most items.
func capJSONList(text string, most int) (string, bool) {
	if !strings.HasPrefix(text, "[") {
		return "", false
	}
	var items []json.RawMessage
	if json.Unmarshal([]byte(text), &items) != nil || len(items) <= most {
		return "", false
	}
	kept, err := json.Marshal(items[:most])
	if err != nil {
		return "", false
	}
	return fmt.Sprintf("%s\n[The list was capped: %d of %d items shown. Narrow the request to see others.]",
		kept, most, len(items)), true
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
