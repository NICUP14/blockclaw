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

func TestTextIsNeverCutForItsLength(t *testing.T) {
	long := strings.Repeat("line of output with ünïcödé\n", 20000) // ~580 kB
	if text := (Trimmer{}).Trim(TextResult(long)).Text(); text != strings.TrimSpace(long) {
		t.Errorf("a long result came back %d characters, want all %d", utf8.RuneCountInString(text), utf8.RuneCountInString(strings.TrimSpace(long)))
	}
}

// Spill saves the whole text and hands over its beginning with a note
// naming the file, the two together within the limit.
func TestSpillSavesTheWholeTextAndShowsItsBeginningWithinTheLimit(t *testing.T) {
	dir := t.TempDir()
	long := strings.Repeat("line of output with ünïcödé\n", 2000)

	text := Spill(dir, long, 6000)
	if len(text) > 6000 || !strings.Contains(text, "too big to read at once") || !strings.Contains(text, dir) {
		t.Fatalf("%d bytes handed over, want at most 6000 with a pointer to the file: …%s", len(text), text[max(0, len(text)-300):])
	}
	files, _ := os.ReadDir(dir)
	if len(files) != 1 {
		t.Fatalf("%d files saved, want 1", len(files))
	}
	if saved, _ := os.ReadFile(dir + "/" + files[0].Name()); string(saved) != long {
		t.Error("the saved file is not the whole result")
	}
	head := text[:strings.Index(text, "\n\n[The result")]
	if !strings.HasPrefix(long, head) {
		t.Error("what is shown is not the result's beginning")
	}
	if want := fmt.Sprintf("%d of %d bytes shown", len(head), len(long)); !strings.Contains(text, want) {
		t.Errorf("the note does not say %q", want)
	}
	// The same text gives the same file and the same note.
	if again := Spill(dir, long, 6000); again != text {
		t.Error("spilling the same text again handed over something else")
	}
}

// Spill counts bytes, the measure tokens are estimated in, and never
// splits a character.
func TestSpillNeverSplitsACharacter(t *testing.T) {
	long := strings.Repeat("日本語", 6000)
	for limit := 5990; limit < 6000; limit++ {
		text := Spill(t.TempDir(), long, limit)
		head := text[:strings.Index(text, "\n\n[The result")]
		if !utf8.ValidString(head) || len(text) > limit {
			t.Errorf("limit %d: %d bytes handed over, the head valid: %v", limit, len(text), utf8.ValidString(head))
		}
	}
}

func TestALongJSONListIsHandedOverWhole(t *testing.T) {
	var items []map[string]int
	for i := 0; i < 180; i++ {
		items = append(items, map[string]int{"id": i})
	}
	encoded, _ := json.Marshal(items)
	if got := (Trimmer{}).Trim(TextResult(string(encoded))).Text(); got != string(encoded) {
		t.Errorf("a list of 180 items was changed: …%s", got[max(0, len(got)-120):])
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

func TestBrokenImagesAreReplacedByNotes(t *testing.T) {
	broken := provider.Block{Type: provider.BlockImage, MediaType: "image/png", Data: "!!not base64!!"}
	unknown := provider.Block{Type: provider.BlockImage, MediaType: "image/x-thing", Data: base64.StdEncoding.EncodeToString([]byte("not an image"))}
	for _, block := range []provider.Block{broken, unknown} {
		out := (Trimmer{}).Trim(Result{Blocks: []provider.Block{block}}).Blocks[0]
		if out.Type != provider.BlockText || !strings.Contains(out.Text, "an image was left out") {
			t.Errorf("an undecodable image became %+v", out)
		}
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
