package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// ceryx runs the CLI and returns its exit code, stdout and stderr.
func ceryx(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := run(args, &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

func writeFile(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
}

func readText(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// fakeNginx writes an nginx script whose -t exits with code and returns its path.
func fakeNginx(t *testing.T, code string) string {
	path := filepath.Join(t.TempDir(), "nginx")
	writeFile(t, path, "#!/bin/sh\necho \"nginx: test exit "+code+"\" >&2\nexit "+code+"\n", 0o755)
	return path
}

// Each construct used by the real ceryx templates.
const nginxTemplate = `lualib {{ default .Env.CERYX_LUALIB_DIR "/usr/local/share/ceryx/lualib" }};
cert {{ default .Env.CERYX_TLS_DEFAULT_CERTIFICATE (default .Env.CERYX_SSL_DEFAULT_CERTIFICATE "/etc/ceryx/ssl/default.crt") }};
{{ with lower .Env.CERYX_TLS_PROTOCOLS }}protocols {{ . }};
{{ end }}{{ if ne (lower (default .Env.CERYX_DISABLE_LETS_ENCRYPT "false")) "true" }}auto_ssl on;{{ else }}auto_ssl off;{{ end }}
log {{ .Env.CERYX_LOG_LEVEL }}; missing [{{ .Env.CERYX_NOT_SET }}]
`

func templates(t *testing.T) (tmplDir, root string) {
	tmplDir, root = t.TempDir(), t.TempDir()
	writeFile(t, filepath.Join(tmplDir, "nginx", "nginx.conf"), nginxTemplate, 0o644)
	writeFile(t, filepath.Join(tmplDir, "nginx", "conf.d", "api.conf"), "listen 8080;\n", 0o644)
	return
}

func TestConfigRender(t *testing.T) {
	tests := []struct {
		env  map[string]string
		want string
	}{
		{nil, "lualib /usr/local/share/ceryx/lualib;\ncert /etc/ceryx/ssl/default.crt;\nauto_ssl on;\nlog info; missing []\n"},
		{map[string]string{"CERYX_SSL_DEFAULT_CERTIFICATE": "/old.crt", "CERYX_TLS_PROTOCOLS": "TLSv1.3", "CERYX_DISABLE_LETS_ENCRYPT": "TRUE", "CERYX_DEBUG": "true", "CERYX_LOG_LEVEL": "warn"},
			"lualib /usr/local/share/ceryx/lualib;\ncert /old.crt;\nprotocols tlsv1.3;\nauto_ssl off;\nlog debug; missing []\n"},
		{map[string]string{"CERYX_SSL_DEFAULT_CERTIFICATE": "/old.crt", "CERYX_TLS_DEFAULT_CERTIFICATE": "/new.crt", "CERYX_LUALIB_DIR": "/lua"},
			"lualib /lua;\ncert /new.crt;\nauto_ssl on;\nlog info; missing []\n"},
	}
	for _, tt := range tests {
		for k, v := range tt.env {
			t.Setenv(k, v)
		}
		tmplDir, root := templates(t)
		code, stdout, stderr := ceryx(t, "config", "render", "--templates-dir", tmplDir, "--config-root", root, "--nginx", fakeNginx(t, "0"), "-o", "json")
		if code != 0 {
			t.Fatalf("%v: exit %d: %s", tt.env, code, stderr)
		}
		if got := readText(t, filepath.Join(root, "nginx", "nginx.conf")); got != tt.want {
			t.Errorf("%v: got\n%s\nwant\n%s", tt.env, got, tt.want)
		}
		wantOut := `{"files":[{"path":"` + filepath.Join(root, "nginx/conf.d/api.conf") + `","changed":true},{"path":"` + filepath.Join(root, "nginx/nginx.conf") + `","changed":true}],"tested":true}`
		if compact(stdout) != wantOut {
			t.Errorf("json: got %s", stdout)
		}
		for k := range tt.env {
			os.Unsetenv(k)
		}
	}
}

func compact(s string) string {
	var b bytes.Buffer
	for _, line := range strings.Split(s, "\n") {
		line = strings.TrimSpace(line)
		line = strings.Replace(line, `": `, `":`, 1)
		b.WriteString(line)
	}
	return b.String()
}

func TestConfigRenderDryRun(t *testing.T) {
	tmplDir, root := templates(t)
	args := []string{"config", "render", "--templates-dir", tmplDir, "--config-root", root, "--no-test"}

	code, stdout, _ := ceryx(t, append(args, "--dry-run")...)
	conf := filepath.Join(root, "nginx", "nginx.conf")
	if code != 0 || !strings.Contains(stdout, "new file "+conf) {
		t.Errorf("dry run on empty root: %d %q", code, stdout)
	}
	if entries, _ := os.ReadDir(root); len(entries) != 0 {
		t.Errorf("dry run wrote %v", entries)
	}

	if code, stdout, stderr := ceryx(t, args...); code != 0 || !strings.Contains(stdout, "rendered "+conf) || !strings.Contains(stderr, "skipped nginx -t") {
		t.Fatalf("render: %d %q %q", code, stdout, stderr)
	}
	t.Setenv("CERYX_LUALIB_DIR", "/lua")
	code, stdout, _ = ceryx(t, append(args, "--dry-run")...)
	if code != 0 || !strings.Contains(stdout, "-lualib /usr/local/share/ceryx/lualib;\n+lualib /lua;\n") || strings.Contains(stdout, "api.conf") {
		t.Errorf("dry run diff: %d %q", code, stdout)
	}
	if !strings.Contains(readText(t, conf), "/usr/local/share/ceryx/lualib") {
		t.Error("dry run changed the file")
	}
}

func TestConfigRenderRollback(t *testing.T) {
	tmplDir, root := templates(t)
	conf := filepath.Join(root, "nginx", "nginx.conf")
	writeFile(t, conf, "old\n", 0o600)

	code, _, stderr := ceryx(t, "config", "render", "--templates-dir", tmplDir, "--config-root", root, "--nginx", fakeNginx(t, "1"))
	if code != exitInvalid || !strings.Contains(stderr, "nginx: test exit 1") {
		t.Errorf("exit %d: %s", code, stderr)
	}
	if got := readText(t, conf); got != "old\n" {
		t.Errorf("not restored: %q", got)
	}
	if _, err := os.Stat(filepath.Join(root, "nginx", "conf.d", "api.conf")); !os.IsNotExist(err) {
		t.Errorf("new file not removed: %v", err)
	}

	// A successful render keeps the existing file's mode.
	if code, _, stderr := ceryx(t, "config", "render", "--templates-dir", tmplDir, "--config-root", root, "--nginx", fakeNginx(t, "0")); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	if fi, _ := os.Stat(conf); fi.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", fi.Mode())
	}
}

func TestConfigRenderUnknownFunction(t *testing.T) {
	tmplDir, root := t.TempDir(), t.TempDir()
	writeFile(t, filepath.Join(tmplDir, "nginx", "bad.conf"), `{{ upper .Env.X }}`, 0o644)
	code, _, stderr := ceryx(t, "config", "render", "--templates-dir", tmplDir, "--config-root", root, "--no-test")
	if code != exitError || !strings.Contains(stderr, "nginx/bad.conf") || !strings.Contains(stderr, `"upper" not defined`) {
		t.Errorf("exit %d: %s", code, stderr)
	}
}

func TestConfigGet(t *testing.T) {
	t.Setenv("CERYX_SQLITE_PATH", "/data/db.sqlite")
	t.Setenv("CERYX_REDIS_PASSWORD", "hunter2")
	t.Setenv("CERYX_TLS_PROTOCOLS", "TLSv1.2 TLSv1.3")
	t.Setenv("CERYX_FOO", "1")

	code, stdout, stderr := ceryx(t, "config", "get", "sqlite_path", "Ceryx_Storage_Backend", "redis_password", "tls_protocols", "log_level")
	want := "CERYX_SQLITE_PATH=/data/db.sqlite\nCERYX_STORAGE_BACKEND=sqlite\nCERYX_REDIS_PASSWORD=********\nCERYX_TLS_PROTOCOLS='TLSv1.2 TLSv1.3'\nCERYX_LOG_LEVEL=info\n"
	if code != 0 || stdout != want {
		t.Errorf("got %d %q", code, stdout)
	}
	if !strings.Contains(stderr, "warning: unknown setting CERYX_FOO") {
		t.Errorf("stderr %q", stderr)
	}

	_, stdout, _ = ceryx(t, "config", "get", "redis_password", "sqlite_path", "--show-secrets", "-v")
	if stdout != "CERYX_REDIS_PASSWORD=hunter2       env\nCERYX_SQLITE_PATH=/data/db.sqlite  env\n" {
		t.Errorf("verbose: %q", stdout)
	}

	_, stdout, _ = ceryx(t, "config", "get", "sqlite_path", "storage_backend", "log_level", "-o", "json")
	if compact(stdout) != `{"CERYX_LOG_LEVEL":{"value":"info","source":"derived"},"CERYX_SQLITE_PATH":{"value":"/data/db.sqlite","source":"env"},"CERYX_STORAGE_BACKEND":{"value":"sqlite","source":"default"}}` {
		t.Errorf("json: %s", stdout)
	}

	code, _, stderr = ceryx(t, "config", "get", "sqlite_pth")
	if code != exitUsage || !strings.Contains(stderr, "did you mean CERYX_SQLITE_PATH?") {
		t.Errorf("unknown: %d %q", code, stderr)
	}

	// All settings: deprecated names appear only when set.
	_, stdout, _ = ceryx(t, "config", "get")
	if !strings.HasPrefix(stdout, "CERYX_DEBUG=false\n") || strings.Contains(stdout, "CERYX_SSL_DEFAULT_CERTIFICATE") {
		t.Errorf("all: %q", stdout)
	}
	t.Setenv("CERYX_SSL_DEFAULT_KEY", "/old.key")
	_, stdout, stderr = ceryx(t, "config", "get")
	if !strings.Contains(stdout, "CERYX_SSL_DEFAULT_KEY=/old.key\n") || !strings.Contains(stderr, "CERYX_SSL_DEFAULT_KEY is deprecated; use CERYX_TLS_DEFAULT_KEY") {
		t.Errorf("deprecated: %q %q", stdout, stderr)
	}
}
