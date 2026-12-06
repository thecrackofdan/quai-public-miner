// SPDX-License-Identifier: GPL-3.0-only
package dashboard

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCompactPresentation(t *testing.T) {
	d := &dashboard{}
	read := func(path string) string {
		r := httptest.NewRequest("GET", path, nil)
		r.Host = "localhost"
		w := httptest.NewRecorder()
		d.serve(w, r)
		if w.Code != 200 {
			t.Fatalf("%s HTTP %d", path, w.Code)
		}
		return w.Body.String()
	}
	html, js, css := read("/"), read("/app.js"), read("/style.css")
	for _, unwanted := range []string{"<th>Inclusion</th>", "<th>Wallet reward</th>"} {
		if strings.Contains(html, unwanted) {
			t.Fatalf("redundant column %s", unwanted)
		}
	}
	if strings.Contains(js, "'Wallet rewards'") || strings.Contains(js, "element('td','Unverified',row)") {
		t.Fatal("redundant reward cells")
	}
	for _, required := range []string{"'Qualified'", "'Published'", "Published — awaiting confirmation", "colSpan=6"} {
		if !strings.Contains(js, required) {
			t.Fatalf("missing %s", required)
		}
	}
	if !strings.Contains(html, "does not guarantee network inclusion or payment") || !strings.Contains(html, "QuaiScan") {
		t.Fatal("missing concise qualification note")
	}
	if !strings.Contains(css, "max-width: 1600px") || !strings.Contains(css, "#workers td:first-child") || !strings.Contains(css, "white-space: nowrap") {
		t.Fatal("missing desktop or worker layout")
	}
}
