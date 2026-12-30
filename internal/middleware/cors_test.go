package middleware

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCORS_PreflightAllowsPATCH(t *testing.T) {
	calledNext := false
	h := CORS(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calledNext = true
		w.WriteHeader(http.StatusTeapot)
	}))

	req := httptest.NewRequest(http.MethodOptions, "/webhook-sources/123", nil)
	req.Header.Set("Origin", "https://nuntix.com.br")
	req.Header.Set("Access-Control-Request-Method", http.MethodPatch)
	rec := httptest.NewRecorder()

	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if calledNext {
		t.Fatal("preflight OPTIONS should not invoke next handler")
	}
	if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "https://nuntix.com.br" {
		t.Fatalf("Access-Control-Allow-Origin = %q, want https://nuntix.com.br", got)
	}

	methods := rec.Header().Get("Access-Control-Allow-Methods")
	foundPatch := false
	for _, m := range strings.Split(methods, ",") {
		if strings.TrimSpace(m) == http.MethodPatch {
			foundPatch = true
			break
		}
	}
	if !foundPatch {
		t.Fatalf("Access-Control-Allow-Methods = %q, expected to include PATCH", methods)
	}
}
