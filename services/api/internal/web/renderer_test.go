package web

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/muriloscolari/attendancemanager/api/internal/config"
)

func TestAllTemplatesParse(t *testing.T) {
	dir := filepath.Join("..", "..", "web", "templates")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read templates dir: %v", err)
	}
	r := NewRendererFromDir(dir, config.Load(), time.UTC)
	for _, entry := range entries {
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".html" {
			continue
		}
		if _, err := r.set.FromCache(entry.Name()); err != nil {
			t.Errorf("template %s failed to parse: %v", entry.Name(), err)
		}
	}
}

func TestHTMLSafeJSONEscapesAttributeBreakout(t *testing.T) {
	got := htmlSafeJSON("x');alert(1);//<script>")
	if strings.Contains(got, "'") || strings.Contains(got, "<") || strings.Contains(got, ">") {
		t.Fatalf("unsafe JSON for HTML attribute: %s", got)
	}
	if !strings.Contains(got, `\u0027`) {
		t.Fatalf("expected escaped single quote, got %s", got)
	}
}
