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
	html, js, css, sceneJs := read("/"), read("/app.js"), read("/style.css"), read("/scene.js")
	for _, unwanted := range []string{"<th>Inclusion</th>", "<th>Wallet reward</th>", "QuaiScan", "awaiting confirmation"} {
		if strings.Contains(html+js, unwanted) {
			t.Fatalf("obsolete presentation %s", unwanted)
		}
	}
	for _, required := range []string{"'Qualified'", "'Published'", "payout_address", "payout_ledger", "historical_workers", "navigator.clipboard", "noopener noreferrer", "https://explorer.qu.ai/", "/^0x[0-9a-fA-F]{40}$/", "dataset.label", "worker-mobile", "activityExpanded", "activityQuery", "renderRejectionReasons", "renderCircuit", "setTheme", "refreshInFlight", "IntersectionObserver"} {
		if !strings.Contains(js, required) {
			t.Fatalf("missing %s", required)
		}
	}
	if strings.Contains(js, "innerHTML") || strings.Contains(js, "explorer.qu.ai/workshare") || strings.Contains(js, "awaiting confirmation") {
		t.Fatal("unsafe dynamic HTML, unverified route or ambiguous publication label")
	}
	for _, required := range []string{"does not guarantee network inclusion or payment", "Submitted", "historical", "sha-rate", "scrypt-rate", "kawpow-rate", "refresh-button", "section-nav", "activity-toggle", "activity-search", "activity-lane", "activity-outcome", "circuit-track", "rejection-reasons", "data-theme-choice", "circuit-scene", "scene-canvas", "scene-controls", "scene-readout", "scene-inspector", "scene-targets", "scene-open", "scene-expand", "data-scene-zone", "Browse every 3D object"} {
		if !strings.Contains(html, required) {
			t.Fatalf("missing %s", required)
		}
	}
	for _, required := range []string{"scene-canvas", "scene-motion", "scene-reset", "scene-mode", "scene-readout", "scene-inspector-title", "scene-inspector-details", "scene-targets", "scene-open", "Pause motion", "Full screen"} {
		if !strings.Contains(sceneJs, required) {
			t.Fatalf("scene.js missing %s", required)
		}
	}
	for _, required := range []string{"text-transform: uppercase", "letter-spacing:", "ui-monospace", "[data-label]", "prefers-reduced-motion", "@media (max-width:", "worker-card", "min-height: 44px", "data-theme=\"daylight\"", "oklch(", ".scene-inspector", ".scene-targets", ".scene-zone-nav", ":fullscreen"} {
		if !strings.Contains(css, required) {
			t.Fatalf("missing responsive or accessible layout: %s", required)
		}
	}
}
