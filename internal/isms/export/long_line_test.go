package export_test

import (
	"fmt"
	"strings"
	"testing"

	"isms.sh/internal/isms/export"
	"isms.sh/internal/isms/store"
)

// A table the editor saved on one line over 64 KB, and the text after it, reach
// the export.
func TestParseDocumentWithLongLine(t *testing.T) {
	table := "<table><tbody><tr><td><p>" + strings.Repeat("cell ", 14_000) + "</p></td></tr></tbody></table>"
	doc, err := store.ParseDocument("doc.md", []byte("---\ntitle: T\n---\nBefore.\n\n"+table+"\n\nAfter.\n"))
	if err != nil {
		t.Fatal(err)
	}
	blocks, err := export.Parse([]byte(doc.Body))
	if err != nil {
		t.Fatal(err)
	}
	if len(blocks) != 3 {
		t.Fatalf("%d blocks, want paragraph, table, paragraph", len(blocks))
	}
	if _, ok := blocks[1].(export.Table); !ok {
		t.Errorf("second block is %T, want a table", blocks[1])
	}
	if last := fmt.Sprintf("%+v", blocks[2]); !strings.Contains(last, "After.") {
		t.Errorf("last block = %s", last)
	}
}
