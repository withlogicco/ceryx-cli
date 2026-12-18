package main

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRun(t *testing.T) {
	var method, path, body string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		method, path, body = r.Method, r.URL.EscapedPath(), string(b)
		switch {
		case r.Method == "GET":
			w.WriteHeader(404)
			w.Write([]byte(`{"detail":"Route not found"}`))
		case strings.Contains(r.URL.Path, "bad"):
			w.WriteHeader(400)
			w.Write([]byte(`{"detail":"Invalid target"}`))
		case strings.Contains(r.URL.Path, "taken"):
			w.WriteHeader(409)
			w.Write([]byte(`{"detail":"Conflict"}`))
		default:
			w.Write([]byte(`{"ok":true}`))
		}
	}))
	defer srv.Close()

	tests := []struct {
		args               []string
		code               int
		method, path, body string
	}{
		{[]string{"routes", "set", "a.com", "app:80", "--enforce-https"}, 0, "POST", "/api/routes",
			`{"settings":{"enforce_https":true},"source":"a.com","target":"app:80"}`},
		{[]string{"routes", "patch", "$wildcard", "--certificate-path", "", "--mtls-verify-depth", "2"}, 0, "PUT", "/api/routes/$wildcard",
			`{"settings":{"certificate_path":null,"mtls_verify_depth":2}}`},
		{[]string{"certs", "patch", "*.a.com", "--meta", `{"vendor":"x"}`}, 0, "PUT", "/api/certificates/%2A.a.com",
			`{"meta":{"vendor":"x"}}`},
		{[]string{"routes", "get", "missing.com"}, exitNotFound, "GET", "/api/routes/missing.com", ""},
		{[]string{"routes", "patch", "bad.com", "--target", "x"}, exitInvalid, "PUT", "/api/routes/bad.com", `{"target":"x"}`},
		{[]string{"routes", "patch", "taken.com", "--target", "x"}, exitConflict, "PUT", "/api/routes/taken.com", `{"target":"x"}`},
		{[]string{"routes", "patch", "a.com"}, exitUsage, "", "", ""},
		{[]string{"routes", "update", "a.com"}, exitUsage, "", "", ""},
		{[]string{"routes", "ls", "-o", "yaml"}, exitUsage, "", "", ""},
	}
	for _, tt := range tests {
		method, path, body = "", "", ""
		var stderr bytes.Buffer
		code := run(append(tt.args, "--api-url", srv.URL), io.Discard, &stderr)
		if code != tt.code || method != tt.method || path != tt.path || body != tt.body {
			t.Errorf("%v: got %d %s %s %s (%s)", tt.args, code, method, path, body, stderr.String())
		}
	}
}

func TestUnavailable(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	srv.Close()
	var stderr bytes.Buffer
	if code := run([]string{"routes", "ls", "--api-url", srv.URL}, io.Discard, &stderr); code != exitUnavailable {
		t.Errorf("got %d (%s)", code, stderr.String())
	}
	if !strings.HasPrefix(stderr.String(), "error: ") {
		t.Errorf("text error: %q", stderr.String())
	}
}

// serve returns a server that answers every request with status and body.
func serve(t *testing.T, status int, body string) string {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(status)
		w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func TestJSONErrors(t *testing.T) {
	url := serve(t, 404, `{"detail":"No route found for a.com"}`)
	want := `{"error":"No route found for a.com (HTTP 404)","code":3}` + "\n"

	var stderr bytes.Buffer
	run([]string{"routes", "get", "a.com", "-o", "json", "--api-url", url}, io.Discard, &stderr)
	if stderr.String() != want {
		t.Errorf("-o json: got %q", stderr.String())
	}

	t.Setenv("CERYX_OUTPUT", "json")
	stderr.Reset()
	run([]string{"routes", "get", "a.com", "--api-url", url}, io.Discard, &stderr)
	if stderr.String() != want {
		t.Errorf("CERYX_OUTPUT=json: got %q", stderr.String())
	}
}

const routeJSON = `{"source":"a.com","target":"app:80","settings":{"mode":"proxy","enforce_https":true,"key_path":null}}`

func TestOutput(t *testing.T) {
	tests := []struct {
		name   string
		status int
		body   string
		args   []string
		want   string
	}{
		{"table", 200, "[" + routeJSON + `,{"source":"long.example.com","target":"b:1","settings":{"mode":"redirect","enforce_https":false}}]`,
			[]string{"routes", "ls"},
			"SOURCE            TARGET  MODE      ENFORCE_HTTPS\n" +
				"a.com             app:80  proxy     true\n" +
				"long.example.com  b:1     redirect  false\n"},
		{"empty table", 200, "[]", []string{"routes", "ls"}, "SOURCE  TARGET  MODE  ENFORCE_HTTPS\n"},
		{"cert table", 200, `[{"domain":"a.com","has_chain":false,"meta":{"vendor":"acme","expires_at":"2027-01-01"}},{"domain":"b.com","has_chain":true}]`,
			[]string{"certs", "ls"},
			"DOMAIN  HAS_CHAIN  EXPIRES_AT  VENDOR\n" +
				"a.com   false      2027-01-01  acme\n" +
				"b.com   true                   \n"},
		{"object", 200, routeJSON, []string{"routes", "get", "a.com"},
			"settings.enforce_https  true\n" +
				"settings.key_path       -\n" +
				"settings.mode           proxy\n" +
				"source                  a.com\n" +
				"target                  app:80\n"},
		{"json", 200, routeJSON, []string{"routes", "get", "a.com", "-o", "json"},
			"{\n  \"settings\": {\n    \"enforce_https\": true,\n    \"key_path\": null,\n    \"mode\": \"proxy\"\n  },\n  \"source\": \"a.com\",\n  \"target\": \"app:80\"\n}\n"},
		{"delete", 204, "", []string{"routes", "rm", "a.com"}, "deleted a.com\n"},
	}
	for _, tt := range tests {
		var stdout, stderr bytes.Buffer
		code := run(append(tt.args, "--api-url", serve(t, tt.status, tt.body)), &stdout, &stderr)
		if code != 0 || stdout.String() != tt.want {
			t.Errorf("%s: got %d %q, want %q (%s)", tt.name, code, stdout.String(), tt.want, stderr.String())
		}
	}
}
