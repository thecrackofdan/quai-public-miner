// SPDX-License-Identifier: GPL-3.0-only

package dashboard

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func TestImmersivePresentation(t *testing.T) {
	d := &dashboard{}
	read := func(path string) string {
		t.Helper()
		r := httptest.NewRequest("GET", path, nil)
		r.Host = "localhost"
		w := httptest.NewRecorder()
		d.serve(w, r)
		if w.Code != 200 {
			t.Fatalf("%s HTTP %d", path, w.Code)
		}
		return w.Body.String()
	}
	html, js, css, scene := read("/"), read("/app.js"), read("/style.css"), read("/scene.js")
	for _, id := range []string{
		"gross-rate", "gross-count", "telemetry-peers", "telemetry-runtime", "mining-status",
		"publication-state", "circuit-scene", "scene-canvas", "scene-inspector",
		"scene-dismiss", "scene-rotate", "scene-expand", "scene-quality", "scene-mode", "scene-targets",
	} {
		if !strings.Contains(html, `id="`+id+`"`) {
			t.Errorf("missing dashboard element %q", id)
		}
	}
	if strings.Index(html, `src="/app.js"`) > strings.Index(html, `src="/scene.js"`) {
		t.Error("shared telemetry adapter must be loaded before its subscriber")
	}
	if strings.Count(js, "fetch(") != 1 || !strings.Contains(js, "fetch('/api/v1/telemetry'") || strings.Contains(scene, "/api/v1/telemetry") {
		t.Error("dashboard must have one same-origin telemetry fetch path")
	}
	if strings.Contains(js+scene, ".innerHTML") || strings.Contains(html, "<table") {
		t.Error("telemetry must use safe text in the scene controls and contextual inspector")
	}
	for _, required := range []string{"100dvh", "touch-action: none", "prefers-reduced-motion", ":fullscreen"} {
		if !strings.Contains(css, required) {
			t.Errorf("missing responsive or accessible layout rule %q", required)
		}
	}
}
