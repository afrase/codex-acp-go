package codexacp

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
)

// Codex's visualize skill has the model name a page it made by a content
// reference, which OpenAI's desktop app shows as the page itself: these
// marks around a JSON object. Any other client would show it raw, as boxes
// and JSON.
const (
	pageOpen  = "\uE200visualize\uE202"
	pageClose = "\uE201"
	// maxPageRef is the longest reference taken, in bytes, its marks
	// too. A stream holds no more than that back.
	maxPageRef = 8 << 10
)

// pageLinks turns each reference to a page in a message into a Markdown
// link to it, [title](<path>), and leaves all other text as it is: a
// reference of another kind, one that doesn't read, and one in a code
// block or a code span. It takes the message in pieces, and holds back
// only what may still become such a reference. Where the pieces are cut
// makes no difference to the text they give, so a message told live and
// the same one from the history read alike.
type pageLinks struct {
	held  string // the start of what may be a reference, not given yet
	line  []byte // the line the text is in, as far as it is given
	fence string // the marks that opened the code block the text is in, if any
}

// linkPages is a whole message with its pages as links.
func linkPages(text string) string {
	var p pageLinks
	return p.write(text) + p.end()
}

// write takes a piece of the message, and gives the text known by now.
func (p *pageLinks) write(piece string) string {
	var out strings.Builder
	text := p.held + piece
	p.held = ""
	for {
		i := pageStart(text)
		p.pass(&out, text[:i])
		text = text[i:]
		if text == "" {
			return out.String()
		}
		if !p.inCode() {
			link, n, known := pageRef(text)
			if !known {
				p.held = text
				return out.String()
			}
			if link != "" {
				if l := len(p.line); l > 0 && (p.line[l-1] == '!' || p.line[l-1] == '\\') {
					out.WriteByte(' ') // else it is an image, or no link at all
				}
				out.WriteString(link)
				p.line = append(p.line, pageOpen...) // the line isn't blank
				text = text[n:]
				continue
			}
		}
		// Not a reference, though one may start inside it.
		p.pass(&out, text[:1])
		text = text[1:]
	}
}

// end gives what is held, as it came: the message goes no further, or
// something else is told before the rest of it.
func (p *pageLinks) end() string {
	var out strings.Builder
	p.pass(&out, p.held)
	p.held = ""
	return out.String()
}

// pass gives text as it is, and follows the lines and code blocks in it.
func (p *pageLinks) pass(out *strings.Builder, text string) {
	out.WriteString(text)
	for {
		line, rest, ended := strings.Cut(text, "\n")
		p.line = append(p.line, line...)
		if !ended {
			return
		}
		p.lineEnded()
		p.line = p.line[:0]
		text = rest
	}
}

// fenceLine is a line that may open or close a code block, in a list or a
// quote too: its marks, and what comes after them.
var fenceLine = regexp.MustCompile("^(?:[ \t>]|[-*+][ \t]|\\d{1,9}[.)][ \t])*(`{3,}|~{3,})(.*)$")

// lineEnded opens or closes a code block, if the line does.
func (p *pageLinks) lineEnded() {
	m := fenceLine.FindSubmatch(p.line)
	if m == nil {
		return
	}
	marks, rest := string(m[1]), string(m[2])
	switch {
	case p.fence == "":
		if marks[0] == '~' || !strings.Contains(rest, "`") { // else a code span
			p.fence = marks
		}
	case strings.HasPrefix(marks, p.fence) && strings.TrimSpace(rest) == "":
		p.fence = ""
	}
}

// inCode says whether the text goes on in a code block, or in a code span
// opened on this line.
func (p *pageLinks) inCode() bool {
	if p.fence != "" {
		return true
	}
	span, run := 0, 0 // the backticks that opened the span, and those just read
	for i := 0; i <= len(p.line); i++ {
		if i < len(p.line) && p.line[i] == '`' {
			run++
			continue
		}
		switch {
		case run == 0:
		case span == 0:
			span = run
		case span == run:
			span = 0
		}
		run = 0
	}
	return span != 0
}

// pageStart is where the first reference in text starts, or what may be
// the start of one at its end; the length of text without either.
func pageStart(text string) int {
	if i := strings.Index(text, pageOpen); i >= 0 {
		return i
	}
	for n := min(len(pageOpen)-1, len(text)); n > 0; n-- {
		if strings.HasSuffix(text, pageOpen[:n]) {
			return len(text) - n
		}
	}
	return len(text)
}

// pageRef reads the reference text starts with: its link and its length,
// or no link when it isn't one after all. It isn't known while its end
// hasn't come. A reference is on one line, so a line's end ends the wait.
func pageRef(text string) (link string, n int, known bool) {
	if len(text) < len(pageOpen) {
		return "", 0, false
	}
	body := text[len(pageOpen):min(len(text), maxPageRef)]
	end := strings.IndexAny(body, pageClose+"\n")
	if end < 0 {
		return "", 0, len(text) >= maxPageRef
	}
	if body[end] == '\n' {
		return "", 0, true
	}
	return pageLink(body[:end]), len(pageOpen) + end + len(pageClose), true
}

// pageLink is the link to the page a reference's JSON names, by its title,
// else its file's name; "" when it names none. The rest of the JSON (its
// mode) says only how OpenAI's app lays the page out.
func pageLink(body string) string {
	var ref struct {
		Path  string `json:"path"`
		Title string `json:"title"`
	}
	if json.Unmarshal([]byte(body), &ref) != nil || strings.TrimSpace(ref.Path) == "" {
		return ""
	}
	to := ref.Path
	switch {
	case strings.HasPrefix(to, "/"):
	case windowsPath.MatchString(to): // as a path, its drive reads as a scheme
		to = "file:///" + strings.ReplaceAll(to, `\`, "/")
	case strings.Contains(to, "://"): // an address, and no file's
		return ""
	case strings.Contains(to, ":"): // as is, what comes before it reads as a scheme
		to = "./" + to
	}
	name := collapse(ref.Title)
	if name == "" {
		name = collapse(to[strings.LastIndexByte(to, '/')+1:])
	}
	if name == "" { // a folder's path
		return ""
	}
	return "[" + linkText.Replace(name) + "](<" + linkPath(to) + ">)"
}

var windowsPath = regexp.MustCompile(`^[A-Za-z]:[\\/]`)

// linkText escapes what Markdown would read in a link's text. The dot too:
// a client may make a link of its own out of a file's name or an address in
// plain text, and inside this link that one would take the click.
var linkText = strings.NewReplacer(`\`, `\\`, "`", "\\`", "*", `\*`, "_", `\_`, "[", `\[`, "]", `\]`,
	"<", `\<`, ">", `\>`, "&", `\&`, "~", `\~`, "|", `\|`, "$", `\$`, ".", `\.`)

// linkPath escapes what doesn't stand for itself in a link's destination
// in angle brackets: what ends it, and what an address or Markdown reads
// as something else. The rest, spaces too, stays readable.
func linkPath(path string) string {
	var out strings.Builder
	for i := range len(path) {
		if c := path[i]; c < ' ' || c == 0x7f || strings.IndexByte(`%#?&<>\`, c) >= 0 {
			fmt.Fprintf(&out, "%%%02X", c)
		} else {
			out.WriteByte(c)
		}
	}
	return out.String()
}
