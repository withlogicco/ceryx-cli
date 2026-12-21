package main

import (
	"fmt"
	"os"
	"sort"
	"strings"
)

// setting is one CERYX_* variable the ceryx image reads. The registry below is the
// CLI's source of truth for names and defaults: flag defaults read from it too.
type setting struct {
	name       string
	def        string
	hasDef     bool
	secret     bool
	derived    bool   // value is computed, like the entrypoint does
	deprecated string // replacement name; shown only when set
	desc       string
}

func reg(name, def, desc string) setting {
	return setting{name: name, def: def, hasDef: true, desc: desc}
}
func none(name, desc string) setting { return setting{name: name, desc: desc} }

var settings = []setting{
	reg("CERYX_DEBUG", "false", "enable debug logging"),
	{name: "CERYX_LOG_LEVEL", derived: true, desc: `nginx log level: "debug" if CERYX_DEBUG=true, else "info"`},
	reg("CERYX_DISABLE_LETS_ENCRYPT", "false", "disable automatic Let's Encrypt certificates"),
	reg("CERYX_LETS_ENCRYPT_CA", "https://acme-v02.api.letsencrypt.org/directory", "ACME directory URL"),
	reg("CERYX_STORAGE_BACKEND", "sqlite", "storage backend: sqlite or redis"),
	reg("CERYX_SQLITE_PATH", "/var/lib/ceryx/db.sqlite", "SQLite database file"),
	reg("CERYX_SQLITE_WAL_MODE", "true", "use SQLite WAL journal mode"),
	reg("CERYX_SQLITE_MMAP_SIZE", "1073741824", "SQLite mmap size in bytes"),
	reg("CERYX_SQLITE_POOL_MODE", "worker", "SQLite connection pool mode"),
	reg("CERYX_REDIS_HOST", "127.0.0.1", "Redis host"),
	reg("CERYX_REDIS_PORT", "6379", "Redis port"),
	{name: "CERYX_REDIS_PASSWORD", secret: true, desc: "Redis password"},
	reg("CERYX_REDIS_PREFIX", "ceryx", "Redis key prefix"),
	reg("CERYX_REDIS_TIMEOUT", "100", "Redis timeout in milliseconds"),
	reg("CERYX_TLS_DEFAULT_CERTIFICATE", "/etc/ceryx/ssl/default.crt", "fallback TLS certificate"),
	reg("CERYX_TLS_DEFAULT_KEY", "/etc/ceryx/ssl/default.key", "fallback TLS private key"),
	none("CERYX_TLS_PROTOCOLS", "nginx ssl_protocols"),
	none("CERYX_TLS_CIPHERS", "nginx ssl_ciphers"),
	none("CERYX_TLS_CIPHERSUITES", "nginx ssl_conf_command Ciphersuites"),
	none("CERYX_TLS_PREFER_SERVER_CIPHERS", "nginx ssl_prefer_server_ciphers"),
	none("CERYX_TLS_ECDH_CURVE", "nginx ssl_ecdh_curve"),
	none("CERYX_TLS_DHPARAM", "nginx ssl_dhparam file"),
	reg("CERYX_MAX_REQUEST_BODY_SIZE", "100m", "nginx client_max_body_size"),
	reg("CERYX_DNS_RESOLVER", "127.0.0.11", "DNS resolver for upstreams"),
	reg("CERYX_ROUTE_SETTINGS_DEFAULT_ENFORCE_HTTPS", "false", "default enforce_https for routes"),
	reg("CERYX_ROUTE_SETTINGS_DEFAULT_MTLS_REQUIRE_CLIENT_CERTIFICATE", "false", "default mtls_require_client_certificate for routes"),
	none("CERYX_MTLS_DEFAULT_TRUSTED_CA", "default CA bundle for client certificates"),
	none("CERYX_MTLS_DEFAULT_VERIFY_DEPTH", "default client certificate verify depth"),
	reg("CERYX_LUALIB_DIR", "/usr/local/share/ceryx/lualib", "Ceryx Lua library directory"),
	reg("CERYX_STATIC_DIR", "/etc/ceryx/static", "static files directory"),
	reg("CERYX_AUTO_SSL_DIR", "/var/lib/ceryx/auto-ssl", "automatic certificate storage directory"),
	reg("CERYX_TEMPLATES_DIR", "/etc/ceryx/templates", "config templates directory"),
	reg("CERYX_CONFIG_ROOT", "/etc", "where rendered config files go"),
	reg("CERYX_PID_FILE", "/run/nginx.pid", "nginx PID file"),
	reg("CERYX_NGINX_BIN", "nginx", "nginx binary"),
	reg("CERYX_API_URL", defaultAPIURL, "Ceryx API URL"),
	reg("CERYX_OUTPUT", outputText, "CLI output format: text or json"),
	{name: "CERYX_SSL_DEFAULT_CERTIFICATE", deprecated: "CERYX_TLS_DEFAULT_CERTIFICATE", desc: "deprecated fallback for CERYX_TLS_DEFAULT_CERTIFICATE"},
	{name: "CERYX_SSL_DEFAULT_KEY", deprecated: "CERYX_TLS_DEFAULT_KEY", desc: "deprecated fallback for CERYX_TLS_DEFAULT_KEY"},
}

// unsupportedSettings are read by the image but not by the CLI.
var unsupportedSettings = map[string]string{
	"CERYX_DOCKERIZE_EXTRA_ARGS": "CERYX_DOCKERIZE_EXTRA_ARGS is not supported by ceryx config render and is ignored",
}

func findSetting(name string) *setting {
	for i := range settings {
		if settings[i].name == name {
			return &settings[i]
		}
	}
	return nil
}

// settingDefault returns a registered setting's default; it panics on unknown names,
// which would be a bug in the CLI.
func settingDefault(name string) string {
	st := findSetting(name)
	if st == nil {
		panic("unregistered setting " + name)
	}
	return st.def
}

// env returns a setting's value from the environment, or its default.
func env(name string) string { return envOr(name, settingDefault(name)) }

// logLevel derives CERYX_LOG_LEVEL the way the entrypoint does, overriding any value.
func logLevel() string {
	if os.Getenv("CERYX_DEBUG") == "true" {
		return "debug"
	}
	return "info"
}

// effective returns a setting's value and where it came from: env, default or derived.
func (st *setting) effective() (string, string) {
	if st.derived {
		return logLevel(), "derived"
	}
	if v := os.Getenv(st.name); v != "" {
		return v, "env"
	}
	return st.def, "default"
}

// normalizeSetting accepts any case and an optional CERYX_ prefix.
func normalizeSetting(name string) string {
	name = strings.ToUpper(name)
	if !strings.HasPrefix(name, "CERYX_") {
		name = "CERYX_" + name
	}
	return name
}

// closestSetting suggests the registered name nearest to name by edit distance.
func closestSetting(name string) string {
	best, bestD := "", -1
	for _, st := range settings {
		if d := editDistance(name, st.name); bestD < 0 || d < bestD {
			best, bestD = st.name, d
		}
	}
	return best
}

func editDistance(a, b string) int {
	prev := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur := make([]int, len(b)+1)
		cur[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev = cur
	}
	return prev[len(b)]
}

// settingWarnings returns warnings about the environment: unknown CERYX_* names
// (likely typos), deprecated names in use and unsupported settings.
func settingWarnings() []string {
	var names []string
	for _, kv := range os.Environ() {
		if name, _, _ := strings.Cut(kv, "="); strings.HasPrefix(name, "CERYX_") {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	var w []string
	for _, name := range names {
		if msg, ok := unsupportedSettings[name]; ok {
			w = append(w, msg)
		} else if st := findSetting(name); st == nil {
			w = append(w, "unknown setting "+name)
		} else if st.deprecated != "" {
			w = append(w, fmt.Sprintf("%s is deprecated; use %s", name, st.deprecated))
		}
	}
	return w
}

func (c *cli) warn(format string, a ...any) {
	fmt.Fprintf(c.stderr, "warning: "+format+"\n", a...)
}
