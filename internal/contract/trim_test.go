package contract

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"hash/crc32"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"os"
	"strings"
	"testing"
	"unicode/utf8"

	"blockclaw/internal/provider"
)

func pngBlock(t *testing.T, width, height int) provider.Block {
	t.Helper()
	picture := image.NewRGBA(image.Rect(0, 0, width, height))
	for x := 0; x < width; x++ {
		picture.Set(x, height/2, color.RGBA{R: 255, A: 255})
	}
	var encoded bytes.Buffer
	if err := png.Encode(&encoded, picture); err != nil {
		t.Fatal(err)
	}
	return provider.Block{Type: provider.BlockImage, MediaType: "image/png", Data: base64.StdEncoding.EncodeToString(encoded.Bytes())}
}

func imageSize(t *testing.T, block provider.Block) (int, int, string) {
	t.Helper()
	raw, err := base64.StdEncoding.DecodeString(block.Data)
	if err != nil {
		t.Fatal(err)
	}
	config, format, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	return config.Width, config.Height, format
}

func TestSmallResultsPassUntouched(t *testing.T) {
	result := (Trimmer{}).Trim(TextResult("  12 layers found  "))
	if result.Text() != "12 layers found" || result.IsError {
		t.Errorf("result = %+v", result)
	}
	if failed := (Trimmer{}).Trim(ErrorResult("no such layer")); !failed.IsError {
		t.Error("the error flag was lost")
	}
}

func TestOversizedTextIsSavedToAFile(t *testing.T) {
	dir := t.TempDir()
	trimmer := Trimmer{SpillDir: func() string { return dir }}
	long := strings.Repeat("line of output with ünïcödé\n", 2000) // ~58 kB

	text := trimmer.Trim(TextResult(long)).Text()
	if n := utf8.RuneCountInString(text); n > headChars+400 {
		t.Errorf("the inline part is %d characters, want about %d", n, headChars)
	}
	if !strings.Contains(text, "The result was cut") || !strings.Contains(text, dir) {
		t.Fatalf("no pointer to the saved file: %s", text[len(text)-300:])
	}

	files, _ := os.ReadDir(dir)
	if len(files) != 1 {
		t.Fatalf("%d files saved, want 1", len(files))
	}
	saved, _ := os.ReadFile(dir + "/" + files[0].Name())
	if string(saved) != strings.TrimSpace(long) {
		t.Error("the saved file is not the full result")
	}
	// The cut must fall on a line break, never inside a character.
	head := text[:strings.Index(text, "\n\n[The result was cut")]
	if !strings.HasSuffix(head, "ünïcödé") {
		t.Errorf("the head does not end on a whole line: %q", head[len(head)-40:])
	}
}

func TestOversizedTextWithoutATaskFolderIsJustCut(t *testing.T) {
	text := (Trimmer{}).Trim(TextResult(strings.Repeat("x", MaxResultChars+1))).Text()
	if len(text) > headChars+200 || !strings.Contains(text, "The result was cut") {
		t.Errorf("result is %d characters: …%s", len(text), text[len(text)-120:])
	}
}

func TestTheLimitCountsCharactersNotBytes(t *testing.T) {
	// Two bytes a character: twice the limit in bytes, within it in characters.
	fits := strings.Repeat("ă", MaxResultChars)
	if text := (Trimmer{}).Trim(TextResult(fits)).Text(); text != fits {
		t.Errorf("a result of %d characters was cut", MaxResultChars)
	}

	long := strings.Repeat("日本語", MaxResultChars) // no line breaks to cut at
	text := (Trimmer{}).Trim(TextResult(long)).Text()
	head := text[:strings.Index(text, "\n\n[The result was cut")]
	if !utf8.ValidString(head) || utf8.RuneCountInString(head) != headChars {
		t.Errorf("the head is %d characters (valid: %v), want %d", utf8.RuneCountInString(head), utf8.ValidString(head), headChars)
	}
	want := fmt.Sprintf("%d of %d characters shown", headChars, 3*MaxResultChars)
	if !strings.Contains(text, want) {
		t.Errorf("the note does not say %q: %s", want, text[len(head):])
	}
}

func TestLongJSONListsAreCapped(t *testing.T) {
	var items []map[string]int
	for i := 0; i < 180; i++ {
		items = append(items, map[string]int{"id": i})
	}
	encoded, _ := json.Marshal(items)
	text := (Trimmer{}).Trim(TextResult(string(encoded))).Text()

	if !strings.Contains(text, "50 of 180 items shown") {
		t.Fatalf("no cap notice: …%s", text[max(0, len(text)-120):])
	}
	list := text[:strings.Index(text, "\n[The list was capped")]
	var kept []map[string]int
	if err := json.Unmarshal([]byte(list), &kept); err != nil || len(kept) != defaultListItems || kept[49]["id"] != 49 {
		t.Errorf("the capped list is not the first %d items: %v", defaultListItems, err)
	}

	short, _ := json.Marshal(items[:10])
	if got := (Trimmer{}).Trim(TextResult(string(short))).Text(); got != string(short) {
		t.Error("a short list was changed")
	}
}

func TestHTMLBecomesReadableText(t *testing.T) {
	page := `<!DOCTYPE html><html><head><title>Ignored</title><style>p{color:red}</style></head>
<body><script>alert("x")</script>
<h1>Building permit</h1>
<p>Apply at the   <a href="https://primarie.example/urbanism">urban planning office</a>.</p>
<ul><li>Floor plan</li><li>Proof of <b>ownership</b></li></ul>
<table><tr><th>Fee</th><td>1%</td></tr></table>
</body></html>`
	text := (Trimmer{}).Trim(TextResult(page)).Text()

	for _, gone := range []string{"<", "alert", "color:red", "Ignored"} {
		if strings.Contains(text, gone) {
			t.Errorf("the text still contains %q:\n%s", gone, text)
		}
	}
	for _, kept := range []string{
		"# Building permit",
		"Apply at the urban planning office (https://primarie.example/urbanism)",
		"- Floor plan",
		"- Proof of ownership",
		"| Fee | 1%",
	} {
		if !strings.Contains(text, kept) {
			t.Errorf("the text lost %q:\n%s", kept, text)
		}
	}
	if strings.Contains(text, "\n\n\n") {
		t.Errorf("blank lines were not collapsed:\n%q", text)
	}

	// Text that merely mentions a tag is not a web page.
	plain := "Use the <b> tag for bold."
	if got := (Trimmer{}).Trim(TextResult(plain)).Text(); got != plain {
		t.Errorf("plain text was treated as HTML: %q", got)
	}
}

func TestLargeImagesAreDownscaled(t *testing.T) {
	result := (Trimmer{}).Trim(Result{Blocks: []provider.Block{pngBlock(t, 3000, 1500)}})
	width, height, format := imageSize(t, result.Blocks[0])
	if width != maxImageSide || height != maxImageSide/2 || format != "png" {
		t.Errorf("downscaled to %dx%d %s, want %dx%d png", width, height, format, maxImageSide, maxImageSide/2)
	}

	// A small image is passed through byte for byte.
	small := pngBlock(t, 200, 100)
	if got := (Trimmer{}).Trim(Result{Blocks: []provider.Block{small}}).Blocks[0]; got.Data != small.Data {
		t.Error("a small image was re-encoded")
	}

	// A large photo stays a JPEG.
	var photo bytes.Buffer
	jpeg.Encode(&photo, image.NewRGBA(image.Rect(0, 0, 2048, 2048)), nil)
	block := provider.Block{Type: provider.BlockImage, MediaType: "image/jpeg", Data: base64.StdEncoding.EncodeToString(photo.Bytes())}
	out := (Trimmer{}).Trim(Result{Blocks: []provider.Block{block}}).Blocks[0]
	if width, height, format := imageSize(t, out); width != maxImageSide || height != maxImageSide || format != "jpeg" || out.MediaType != "image/jpeg" {
		t.Errorf("photo became %dx%d %s (%s)", width, height, format, out.MediaType)
	}
}

func TestBrokenAndExcessImagesAreReplacedByNotes(t *testing.T) {
	broken := provider.Block{Type: provider.BlockImage, MediaType: "image/png", Data: "!!not base64!!"}
	unknown := provider.Block{Type: provider.BlockImage, MediaType: "image/x-thing", Data: base64.StdEncoding.EncodeToString([]byte("not an image"))}
	for _, block := range []provider.Block{broken, unknown} {
		out := (Trimmer{}).Trim(Result{Blocks: []provider.Block{block}}).Blocks[0]
		if out.Type != provider.BlockText || !strings.Contains(out.Text, "an image was left out") {
			t.Errorf("an undecodable image became %+v", out)
		}
	}

	var many []provider.Block
	for i := 0; i < defaultImages+3; i++ {
		many = append(many, pngBlock(t, 10, 10))
	}
	out := (Trimmer{}).Trim(Result{Blocks: many})
	if countImages(out.Blocks) != defaultImages {
		t.Errorf("%d images kept, want %d", countImages(out.Blocks), defaultImages)
	}
	if last := out.Blocks[len(out.Blocks)-1]; last.Text != fmt.Sprintf("[%d more images were left out]", 3) {
		t.Errorf("last block = %+v", last)
	}
}

// A Trimmer given its own caps (the kernel's settings) keeps that many
// list items and images.
func TestATrimmerKeepsTheListItemsAndImagesItIsGiven(t *testing.T) {
	trimmer := Trimmer{ListItems: 3, Images: 1}
	text := trimmer.Trim(TextResult(`[1,2,3,4,5]`)).Text()
	if !strings.HasPrefix(text, "[1,2,3]\n") || !strings.Contains(text, "3 of 5 items shown") {
		t.Errorf("capped list = %q", text)
	}
	out := trimmer.Trim(Result{Blocks: []provider.Block{pngBlock(t, 10, 10), pngBlock(t, 10, 10)}})
	if countImages(out.Blocks) != 1 {
		t.Errorf("%d images kept, want 1", countImages(out.Blocks))
	}
}

func TestASecretHiddenInAPagesEncodingIsRedactedOnceDecoded(t *testing.T) {
	page := `<!DOCTYPE html><html><body><p>token: s&#101;cret-value</p></body></html>`
	redact := func(text string) string { return strings.ReplaceAll(text, "secret-value", "[redacted]") }
	// The caller redacts first, as it must; the encoded form slips past.
	text := (Trimmer{Redact: redact}).Trim(TextResult(redact(page))).Text()
	if strings.Contains(text, "secret-value") || !strings.Contains(text, "token: [redacted]") {
		t.Errorf("text = %q, want the decoded secret redacted", text)
	}
}

func TestAnImageClaimingHugeDimensionsIsNotDecoded(t *testing.T) {
	raw, _ := base64.StdEncoding.DecodeString(pngBlock(t, 1, 1).Data)
	// The header chunk follows the 8-byte signature: length, "IHDR", then
	// width and height. Claim 60000×60000 and fix the checksum.
	header := raw[8+4 : 8+4+4+13]
	binary.BigEndian.PutUint32(header[4:], 60000)
	binary.BigEndian.PutUint32(header[8:], 60000)
	binary.BigEndian.PutUint32(raw[8+4+4+13:], crc32.ChecksumIEEE(header))
	block := provider.Block{Type: provider.BlockImage, MediaType: "image/png", Data: base64.StdEncoding.EncodeToString(raw)}

	out := (Trimmer{}).Trim(Result{Blocks: []provider.Block{block}}).Blocks[0]
	if out.Type != provider.BlockText || !strings.Contains(out.Text, "60000×60000 pixels") {
		t.Errorf("a huge image became %+v", out)
	}
}
