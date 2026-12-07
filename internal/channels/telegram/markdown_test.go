package telegram

import (
	"regexp"
	"strings"
	"testing"
	"time"
)

func TestToHTML(t *testing.T) {
	cases := []struct {
		name, in, want string
	}{
		{"plain text", "Nothing special here.", "Nothing special here."},
		{"escaping", "a < b && c > d", "a &lt; b &amp;&amp; c &gt; d"},
		{"entities are text", "&amp; <b>", "&amp;amp; &lt;b&gt;"},

		{"bold", "this is **bold** text", "this is <b>bold</b> text"},
		{"italic with asterisks", "this is *italic* text", "this is <i>italic</i> text"},
		{"italic with underscores", "this is _italic_ text", "this is <i>italic</i> text"},
		{"bold and italic", "***both***", "<b><i>both</i></b>"},
		{"italic inside bold", "**bold *both***", "<b>bold <i>both</i></b>"},
		{"bold inside italic", "*it **bold***", "<i>it <b>bold</b></i>"},
		{"bold inside underscores", "_it **bold** it_", "<i>it <b>bold</b> it</i>"},
		{"emphasis is escaped inside", "**a < b**", "<b>a &lt; b</b>"},
		{"bold next to punctuation", "(**note:** fine)", "(<b>note:</b> fine)"},
		{"bold without spaces around", "这是**重要**的", "这是<b>重要</b>的"},

		{"unclosed bold", "an **unclosed marker", "an **unclosed marker"},
		{"unclosed italic", "an *unclosed marker", "an *unclosed marker"},
		{"unclosed underscore", "an _unclosed marker", "an _unclosed marker"},
		{"unclosed bold, closed italic", "**a*", "*<i>a</i>"},
		{"emphasis stops at the line end", "**one\ntwo**", "**one\ntwo**"},
		{"lone asterisks", "5 * 3 * 2", "5 * 3 * 2"},
		{"arithmetic", "2*3*4 and 2**3**2", "2*3*4 and 2**3**2"},
		{"glob patterns", "matches *.go and *.md, or src/**", "matches *.go and *.md, or src/**"},
		{"empty emphasis", "**** and __", "**** and __"},

		{"snake case", "set max_send_file and min_send_file", "set max_send_file and min_send_file"},
		{"file names", "see file_names.txt or my_file_name.go", "see file_names.txt or my_file_name.go"},
		{"dunder names", "call __init__ first", "call __init__ first"},
		{"underscore inside a word", "dataș_new_final", "dataș_new_final"},
		{"italic around snake case", "_use max_text here_", "<i>use max_text here</i>"},

		{"code span", "run `go test ./...` now", "run <code>go test ./...</code> now"},
		{"markup inside code", "`**not bold** _x_ [a](https://b)`", "<code>**not bold** _x_ [a](https://b)</code>"},
		{"code is escaped", "`a<b>&c`", "<code>a&lt;b&gt;&amp;c</code>"},
		{"double backticks", "`` a`b ``", "<code>a`b</code>"},
		{"unclosed backtick", "a ` b", "a ` b"},
		{"code inside bold", "**use `x_y`**", "<b>use <code>x_y</code></b>"},
		{"delimiter inside code does not close", "*a `*` b*", "<i>a <code>*</code> b</i>"},

		{"link", "see [the docs](https://example.com/a?b=1&c=2)", `see <a href="https://example.com/a?b=1&amp;c=2">the docs</a>`},
		{"link with quote in target", `[x](https://example.com/"q")`, `<a href="https://example.com/&quot;q&quot;">x</a>`},
		{"link with parentheses", "[wiki](https://en.wikipedia.org/wiki/Go_(game))", `<a href="https://en.wikipedia.org/wiki/Go_(game)">wiki</a>`},
		{"link with bold label", "[**now**](https://example.com)", `<a href="https://example.com"><b>now</b></a>`},
		{"bold link", "**[now](https://example.com)**", `<b><a href="https://example.com">now</a></b>`},
		{"mailto link", "[mail](mailto:a@example.com)", `<a href="mailto:a@example.com">mail</a>`},
		{"tg link", "[owner](tg://user?id=1)", `<a href="tg://user?id=1">owner</a>`},
		{"scheme in capitals", "[x](HTTPS://example.com)", `<a href="HTTPS://example.com">x</a>`},
		{"javascript link", "[click](javascript:alert(1))", "click (javascript:alert(1))"},
		{"file link", "[plan](file:///etc/passwd)", "plan (file:///etc/passwd)"},
		{"relative link", "[notes](docs/a_b.md)", "notes (docs/a_b.md)"},
		{"unsafe link is escaped", "[a<b](x:<y>)", "a&lt;b (x:&lt;y&gt;)"},
		{"label equal to target", "[docs/a.md](docs/a.md)", "docs/a.md"},
		{"brackets without target", "array[0] and [note] (see)", "array[0] and [note] (see)"},
		{"link with a space in target", "[a](b c)", "[a](b c)"},
		{"link inside a link label", "[a [b](https://b.example) c](https://a.example)", `<a href="https://a.example">a [b](https://b.example) c</a>`},
		{"underscores in link target", "_see [doc](https://example.com/a_b_c)_", `<i>see <a href="https://example.com/a_b_c">doc</a></i>`},

		{"bare url keeps underscores", "open https://example.com/_next/_static_/x_y now", "open https://example.com/_next/_static_/x_y now"},
		{"bare url keeps asterisks", "*see https://example.com/a*b for it*", "<i>see https://example.com/a*b for it</i>"},
		{"bold bare url", "**https://example.com/a_b**", "<b>https://example.com/a_b</b>"},
		{"bare url is escaped", "https://example.com/?a=1&b=2", "https://example.com/?a=1&amp;b=2"},

		{"escaped asterisks", `\*not italic\*`, "*not italic*"},
		{"escaped underscore and bracket", `\_x\_ \[a](https://b)`, "_x_ [a](https://b)"},
		{"backslash elsewhere stays", `C:\Users\me and \d+\.\d+`, `C:\Users\me and \d+\.\d+`},

		{"heading", "# Summary", "<b>Summary</b>"},
		{"deep heading", "### Next steps", "<b>Next steps</b>"},
		{"heading that is already bold", "## **Result** for `x`", "<b>Result for <code>x</code></b>"},
		{"hashtag is not a heading", "#tag and #1", "#tag and #1"},
		{"seven hashes are not a heading", "####### x", "####### x"},

		{"dash list", "- one\n- two", "• one\n• two"},
		{"asterisk list", "* one\n* **two**", "• one\n• <b>two</b>"},
		{"nested list", "- one\n  - inner", "• one\n  • inner"},
		{"ordered list", "1. first\n2. *second*", "1. first\n2. <i>second</i>"},
		{"negative number is not a list", "-5 degrees", "-5 degrees"},
		{"bold line is not a list", "**Total:** 5", "<b>Total:</b> 5"},

		{"code block", "```\na < b\n**x**\n```", "<pre>a &lt; b\n**x**</pre>"},
		{"code block with language", "before\n```go\nfmt.Println(\"_x_\")\n```\nafter", "before\n<pre><code class=\"language-go\">fmt.Println(\"_x_\")</code></pre>\nafter"},
		{"code block with odd language", "```\"><b>\nx\n```", "<pre>x</pre>"},
		{"unclosed code block", "```sh\nls *\n# not a heading", "<pre><code class=\"language-sh\">ls *\n# not a heading</code></pre>"},
		{"longer fence holds a shorter one", "````\n```\nx\n```\n````", "<pre>```\nx\n```</pre>"},
		{"triple backticks on one line", "```x < y```", "<code>x &lt; y</code>"},
		{"windows line endings", "**a**\r\n- b", "<b>a</b>\n• b"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := toHTML(c.in)
			if got != c.want {
				t.Errorf("toHTML(%q)\n got %q\nwant %q", c.in, got, c.want)
			}
			if err := checkHTML(got); err != "" {
				t.Errorf("toHTML(%q) = %q: %s", c.in, got, err)
			}
		})
	}
}

func TestToPlain(t *testing.T) {
	cases := []struct {
		name, in, want string
	}{
		{"nothing is escaped", "a < b && c > d", "a < b && c > d"},
		{"emphasis", "**bold** and *italic* and _more_", "bold and italic and more"},
		{"nested emphasis", "***both*** **a *b***", "both a b"},
		{"unclosed stays", "an **unclosed marker", "an **unclosed marker"},
		{"snake case", "max_send_file", "max_send_file"},
		{"code span", "run `go test` now", "run go test now"},
		{"link", "see [the docs](https://example.com)", "see the docs (https://example.com)"},
		{"link named by its target", "[https://example.com](https://example.com)", "https://example.com"},
		{"heading", "## Next steps", "Next steps"},
		{"lists", "- one\n* two\n1. three", "• one\n• two\n1. three"},
		{"code block", "```go\nx := 1\n```", "x := 1"},
		{"escapes", `\*literal\*`, "*literal*"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := toPlain(c.in); got != c.want {
				t.Errorf("toPlain(%q)\n got %q\nwant %q", c.in, got, c.want)
			}
		})
	}
}

// awkward are inputs with markup that is unfinished, crossed or nested in
// ways a model can produce when a message is cut short.
var awkward = []string{
	"", "*", "**", "***", "_", "`", "```", "[", "](", "[]()", "[a](", "[a]()", "\\",
	"**a *b** c*", "*a **b* c**", "_a *b_ c*", "*a _b* c_", "***a** b*", "***a* b**",
	"**a `b** c`", "`a **b` c**", "[a **b](https://x) c**", "**[a](https://x**)",
	"[a](https://x \"t\")", "[[a]](https://x)", "[a]((https://x))", "![img](https://x/y.png)",
	"<b>**x**</b>", "**<i>**", "`<pre>`", "```\n</pre><b>", "```go\n```\n```",
	"# **a", "# `a", "- *a", "- [a](https://x", "_a_b_c_", "*a*b*c*", "**a****b**",
	"a\\", "\\`a`", "`` ` ``", "```a``", "https://x/**a", "*https://x*", "_https://x/_a_",
	"\u00a0*a*\u00a0", "**é**", "_é_é_", "*\xff*", "\xff\xfe**a\xff**",
}

func TestToHTMLIsAlwaysWellFormed(t *testing.T) {
	inputs := append([]string{}, awkward...)
	// Every pair glued together reaches combinations nobody thought of.
	for _, a := range awkward {
		for _, b := range awkward {
			inputs = append(inputs, a+b, a+" "+b, a+"\n"+b)
		}
	}
	for _, in := range inputs {
		if problem := checkHTML(toHTML(in)); problem != "" {
			t.Errorf("toHTML(%q) = %q: %s", in, toHTML(in), problem)
		}
	}
}

func TestRenderingStaysFastOnHostileInput(t *testing.T) {
	const size = 20000
	inputs := map[string]string{
		"stray asterisks":   strings.Repeat("*a ", size),
		"stray bold":        strings.Repeat("**a ", size),
		"stray underscores": strings.Repeat("_a ", size),
		"stray backticks":   strings.Repeat("`a ``b ", size),
		"open brackets":     strings.Repeat("[", size),
		"open links":        strings.Repeat("[a](", size),
		"deep nesting":      strings.Repeat("*_", size) + "a" + strings.Repeat("_*", size),
		"deep labels":       strings.Repeat("[a", size) + strings.Repeat("](https://x)", size),
	}
	for name, in := range inputs {
		t.Run(name, func(t *testing.T) {
			start := time.Now()
			out := toHTML(in)
			// Quadratic behaviour would take minutes here; the generous
			// bound only keeps a slow machine from failing the test.
			if took := time.Since(start); took > 5*time.Second {
				t.Errorf("rendering took %s", took)
			}
			if problem := checkHTML(out); problem != "" {
				t.Errorf("output is not well formed: %s", problem)
			}
		})
	}
}

func FuzzToHTML(f *testing.F) {
	for _, seed := range awkward {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, in string) {
		if problem := checkHTML(toHTML(in)); problem != "" {
			t.Errorf("toHTML(%q) = %q: %s", in, toHTML(in), problem)
		}
		toPlain(in)
	})
}

// knownTag matches exactly the tags toHTML may write.
var knownTag = regexp.MustCompile(`<(/?)(b|i|code|pre|a)( href="[^"<>]*"| class="language-[A-Za-z0-9+\-_#.]*")?>`)

// checkHTML reports what is wrong with rendered HTML: a tag that is not
// closed in order, or a "<" or ">" that got through without escaping. It
// returns "" when the HTML is well formed.
func checkHTML(html string) string {
	var open []string
	for _, tag := range knownTag.FindAllStringSubmatch(html, -1) {
		closing, name := tag[1] == "/", tag[2]
		if !closing {
			open = append(open, name)
			continue
		}
		if len(open) == 0 || open[len(open)-1] != name {
			return "</" + name + "> does not close the innermost open tag"
		}
		open = open[:len(open)-1]
	}
	if len(open) > 0 {
		return "<" + open[len(open)-1] + "> is never closed"
	}
	if rest := knownTag.ReplaceAllString(html, ""); strings.ContainsAny(rest, "<>") {
		return "an angle bracket is not escaped"
	}
	return ""
}
