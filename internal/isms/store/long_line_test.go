package store

import (
	"bufio"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

// The document editor saves a whole table as one line, so lines over 64 KB are
// ordinary content.

func TestParseFrontmatterLongBodyLine(t *testing.T) {
	for _, size := range []int{bufio.MaxScanTokenSize, 1 << 20} {
		long := strings.Repeat("x", size)
		// content is what follows the closing ---, want is the expected body.
		for name, tc := range map[string]struct{ content, want string }{
			"first":            {long + "\nmiddle\nlast\n", "\n" + long + "\nmiddle\nlast"},
			"middle":           {"first\n" + long + "\nlast\n", "\nfirst\n" + long + "\nlast"},
			"last":             {"first\n" + long + "\n", "\nfirst\n" + long},
			"last, no newline": {"first\n" + long, "\nfirst\n" + long},
		} {
			t.Run(fmt.Sprintf("%d/%s", size, name), func(t *testing.T) {
				fm, body, err := parseFrontmatter("---\ntitle: T\n---\n" + tc.content)
				if err != nil {
					t.Fatalf("parseFrontmatter: %v", err)
				}
				if fm != "title: T" {
					t.Errorf("frontmatter = %q", fm)
				}
				if body != tc.want {
					t.Errorf("body is %d bytes, want %d", len(body), len(tc.want))
				}
			})
		}
	}
}

func TestParseDocumentLongFrontmatterLine(t *testing.T) {
	content := "---\ndescription: " + strings.Repeat("d", 100_000) + "\ntitle: After the long line\n---\nThe body.\n"
	doc, err := ParseDocument("doc.md", []byte(content))
	if err != nil {
		t.Fatalf("ParseDocument: %v", err)
	}
	if doc.Frontmatter.Title != "After the long line" {
		t.Errorf("title = %q", doc.Frontmatter.Title)
	}
	if doc.Body != "\nThe body." {
		t.Errorf("body = %q", doc.Body)
	}
}

func TestDocumentBodyAtRefLongLine(t *testing.T) {
	st := initBareStore(t, t.TempDir())
	absPath := filepath.Join(st.Root(), "documents", "test", "doc.md")
	long := strings.Repeat("x", 70_000)
	head := "---\ndocument_id: d\ntitle: T\nstatus: draft\n---\n" + long + "\n"

	bodyAt := func(tail string) string {
		t.Helper()
		hash, err := st.CommitFile(absPath, []byte(head+tail+"\n"), "A", "a@test.com", tail)
		if err != nil {
			t.Fatalf("commit: %v", err)
		}
		body, err := st.DocumentBodyAtRef(hash, "documents/test/doc.md")
		if err != nil {
			t.Fatalf("DocumentBodyAtRef: %v", err)
		}
		if body != "\n"+long+"\n"+tail {
			t.Errorf("text after the long line was cut off: body is %d bytes, want it to end with %q", len(body), tail)
		}
		return body
	}
	if bodyAt("First ending.") == bodyAt("Second ending.") {
		t.Error("the two commits give the same body")
	}
}

func TestFindDocumentByIDLongLine(t *testing.T) {
	st := initBareStore(t, t.TempDir())
	commitTestDoc(t, st, "documents/test/doc.md", "long-1", "Long", strings.Repeat("x", 70_000)+"\n")
	if path := st.FindDocumentByID("long-1"); !strings.HasSuffix(path, "documents/test/doc.md") {
		t.Errorf("path = %q", path)
	}
}

// parseFrontmatterDefaultLimit is a verbatim copy of parseFrontmatter as it was
// with bufio's default line limit, to show that shorter lines parse as before.
func parseFrontmatterDefaultLimit(content string) (string, string, error) {
	scanner := bufio.NewScanner(strings.NewReader(content))

	// Expect opening ---
	if !scanner.Scan() || strings.TrimSpace(scanner.Text()) != "---" {
		return "", content, fmt.Errorf("no frontmatter found")
	}

	var fmLines []string
	for scanner.Scan() {
		line := scanner.Text()
		if strings.TrimSpace(line) == "---" {
			break
		}
		fmLines = append(fmLines, line)
	}

	// Rest is body
	var bodyLines []string
	for scanner.Scan() {
		bodyLines = append(bodyLines, scanner.Text())
	}

	fm := strings.Join(fmLines, "\n")
	body := strings.Join(bodyLines, "\n")
	if body != "" {
		body = "\n" + body
	}

	return fm, body, nil
}

// parseFrontmatterReference states what parseFrontmatter returns, without bufio.
func parseFrontmatterReference(content string) (string, string, error) {
	lines := strings.Split(content, "\n")
	if lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	for i := range lines {
		lines[i] = strings.TrimSuffix(lines[i], "\r")
	}
	if len(lines) == 0 || strings.TrimSpace(lines[0]) != "---" {
		return "", content, fmt.Errorf("no frontmatter found")
	}
	fm, body := lines[1:], []string(nil)
	for i, line := range fm {
		if strings.TrimSpace(line) == "---" {
			fm, body = fm[:i], fm[i+1:]
			break
		}
	}
	rest := strings.Join(body, "\n")
	if rest != "" {
		rest = "\n" + rest
	}
	return strings.Join(fm, "\n"), rest, nil
}

func longestLine(content string) int {
	longest := 0
	for _, line := range strings.Split(content, "\n") {
		longest = max(longest, len(line))
	}
	return longest
}

func FuzzParseFrontmatter(f *testing.F) {
	for _, seed := range []string{
		"---\ntitle: T\n---\nBody\n",
		"---\r\ntitle: T\r\n---\r\nBody\r\n",
		"---\ntitle: T\n---\nBody\r",
		"---\ntitle: T\n---\nBody",
		"---",
		"",
		"---\na: 1\n---\nbefore\n---\nafter\n",
		"---\na: \x00\n---\n\x00\n",
		"---\na: \xff\xfe\n---\n\xc3\n",
		"\ufeff---\na: 1\n---\nBody\n",
		"---\na: 1\n---\nBody\n\n\n",
		"---\na: 1\n",
		"no frontmatter\n",
	} {
		// pad/200000 picks where the filler goes: start, inside, end.
		for _, at := range []uint32{0, 5, uint32(len(seed))} {
			for _, n := range []uint32{0, 65535, 65536, 65537} {
				f.Add(seed, at*200_000+n)
			}
		}
	}

	check := func(t *testing.T, content string) {
		t.Helper()
		fm, body, err := parseFrontmatter(content)

		wantFM, wantBody, wantErr := parseFrontmatterReference(content)
		if fm != wantFM || body != wantBody || (err == nil) != (wantErr == nil) {
			t.Fatalf("%d bytes differ from the reference: fm %d/%d bytes, body %d/%d bytes, err %v/%v",
				len(content), len(fm), len(wantFM), len(body), len(wantBody), err, wantErr)
		}

		if longestLine(content) >= bufio.MaxScanTokenSize-512 {
			return
		}
		oldFM, oldBody, oldErr := parseFrontmatterDefaultLimit(content)
		if fm != oldFM || body != oldBody || (err == nil) != (oldErr == nil) {
			t.Fatalf("short lines parse differently than before: %q: (%q, %q, %v), was (%q, %q, %v)",
				content, fm, body, err, oldFM, oldBody, oldErr)
		}
	}

	f.Fuzz(func(t *testing.T, content string, pad uint32) {
		check(t, content)
		if n := int(pad % 200_000); n > 0 {
			at := int(pad/200_000) % (len(content) + 1)
			check(t, content[:at]+strings.Repeat("x", n)+content[at:])
		}
	})
}
