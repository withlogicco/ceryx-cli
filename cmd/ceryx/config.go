package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"text/template"

	"github.com/pmezard/go-difflib/difflib"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

func configCmd(c *cli) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "config",
		Short: "Show settings and render the nginx config",
		RunE:  group,
	}

	var verbose, showSecrets bool
	get := &cobra.Command{
		Use:   "get [SETTING...]",
		Short: "Show the effective value of CERYX_* settings",
		Long: `Show the effective value of each CERYX_* setting: from the environment, otherwise
its default. Names are case-insensitive and the CERYX_ prefix is optional.

Text output is KEY=VALUE lines that a shell can source. Secret values print as
******** unless --show-secrets is given.`,
		Example: `  ceryx config get
  ceryx config get sqlite_path storage_backend
  eval "$(ceryx config get)"`,
		RunE: func(_ *cobra.Command, args []string) error {
			return c.configGet(args, verbose, showSecrets)
		},
	}
	get.Flags().BoolVarP(&verbose, "verbose", "v", false, "show where each value comes from (env, default or derived)")
	get.Flags().BoolVar(&showSecrets, "show-secrets", false, "print secret values instead of ********")

	var dryRun, noTest bool
	render := &cobra.Command{
		Use:   "render",
		Short: "Render config templates and check them with nginx -t",
		Long: `Render every file under --templates-dir to the same relative path under
--config-root, with the templates' .Env set to the environment. This replaces the
dockerize step of the ceryx image's entrypoint.

Files are replaced atomically. Then the config is checked with
"nginx -t -c <config-root>/nginx/nginx.conf"; if the check fails, every file is put
back as it was and the command exits 6.`,
		Args: nargs(0),
		RunE: func(*cobra.Command, []string) error {
			res, err := c.renderConfig(dryRun, noTest)
			if err != nil {
				return err
			}
			return c.print(res, func(w io.Writer) error {
				for _, f := range res.Files {
					switch {
					case !dryRun:
						fmt.Fprintln(w, "rendered", f.Path)
					case f.isNew:
						fmt.Fprintln(w, "new file", f.Path)
					default:
						io.WriteString(w, f.Diff)
					}
				}
				return nil
			})
		},
	}
	render.Flags().BoolVar(&dryRun, "dry-run", false, "write nothing; print a diff against the files on disk")
	render.Flags().BoolVar(&noTest, "no-test", false, "skip the nginx -t check")
	c.renderFlags(render.Flags())
	c.nginxFlag(render.Flags())

	cmd.AddCommand(get, render)
	return cmd
}

// renderFlags adds the flags that locate templates and rendered config.
func (c *cli) renderFlags(f *pflag.FlagSet) {
	f.StringVar(&c.templatesDir, "templates-dir", env("CERYX_TEMPLATES_DIR"), "config templates directory (env CERYX_TEMPLATES_DIR)")
	f.StringVar(&c.configRoot, "config-root", env("CERYX_CONFIG_ROOT"), "where rendered config goes (env CERYX_CONFIG_ROOT)")
}

func (c *cli) nginxFlag(f *pflag.FlagSet) {
	f.StringVar(&c.nginx, "nginx", env("CERYX_NGINX_BIN"), "nginx binary (env CERYX_NGINX_BIN)")
}

type settingValue struct {
	Value  string `json:"value"`
	Source string `json:"source"`
}

func (c *cli) configGet(args []string, verbose, showSecrets bool) error {
	var list []*setting
	if len(args) == 0 {
		for i := range settings {
			if st := &settings[i]; st.deprecated == "" || os.Getenv(st.name) != "" {
				list = append(list, st)
			}
		}
	}
	for _, a := range args {
		name := normalizeSetting(a)
		st := findSetting(name)
		if st == nil {
			return usageError{fmt.Errorf("unknown setting %s; did you mean %s?", name, closestSetting(name))}
		}
		list = append(list, st)
	}
	for _, w := range settingWarnings() {
		c.warn("%s", w)
	}

	values := make([]settingValue, len(list))
	for i, st := range list {
		v, src := st.effective()
		if st.secret && v != "" && !showSecrets {
			v = "********"
		}
		values[i] = settingValue{v, src}
	}
	if c.jsonOutput() {
		m := map[string]settingValue{}
		for i, st := range list {
			m[st.name] = values[i]
		}
		return writeJSON(c.stdout, m)
	}
	tw := newTabWriter(c.stdout)
	for i, st := range list {
		if verbose {
			fmt.Fprintf(tw, "%s=%s\t%s\n", st.name, shellQuote(values[i].Value), values[i].Source)
		} else {
			fmt.Fprintf(tw, "%s=%s\n", st.name, shellQuote(values[i].Value))
		}
	}
	return tw.Flush()
}

// Pathname expansion doesn't happen in shell assignments, so glob characters are safe.
var shellSafe = regexp.MustCompile(`^[A-Za-z0-9_./:@%+,=*?\[\]-]*$`)

func shellQuote(v string) string {
	if shellSafe.MatchString(v) {
		return v
	}
	return "'" + strings.ReplaceAll(v, "'", `'\''`) + "'"
}

type renderedFile struct {
	Path    string `json:"path"`
	Changed bool   `json:"changed"`
	Diff    string `json:"diff,omitempty"`

	content []byte
	old     []byte // previous content, for rollback
	isNew   bool
	mode    fs.FileMode
}

type renderResult struct {
	Files  []*renderedFile `json:"files"`
	Tested bool            `json:"tested"`
}

// templateEnv is the environment templates see, with CERYX_LOG_LEVEL derived as the
// entrypoint does.
func templateEnv() map[string]string {
	m := map[string]string{}
	for _, kv := range os.Environ() {
		k, v, _ := strings.Cut(kv, "=")
		m[k] = v
	}
	m["CERYX_LOG_LEVEL"] = logLevel()
	return m
}

func str(v any) string {
	switch v := v.(type) {
	case nil:
		return ""
	case string:
		return v
	}
	return fmt.Sprint(v)
}

// templateFuncs are the dockerize functions the ceryx templates use. text/template
// fails to parse a template that calls any other non-builtin function.
var templateFuncs = template.FuncMap{
	"default": func(value, fallback any) string {
		if s := str(value); s != "" {
			return s
		}
		return str(fallback)
	},
	"lower": strings.ToLower,
}

// renderTemplates renders every regular file under the templates directory, sorted,
// in memory.
func (c *cli) renderTemplates() ([]*renderedFile, error) {
	data := struct{ Env map[string]string }{templateEnv()}
	var files []*renderedFile
	err := filepath.WalkDir(c.templatesDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		rel, err := filepath.Rel(c.templatesDir, path)
		if err != nil {
			return err
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		// missingkey=zero makes a missing .Env.X render as "", not "<no value>".
		t, err := template.New(rel).Funcs(templateFuncs).Option("missingkey=zero").Parse(string(src))
		if err != nil {
			return err
		}
		var buf bytes.Buffer
		if err := t.Execute(&buf, data); err != nil {
			return err
		}
		files = append(files, &renderedFile{Path: filepath.Join(c.configRoot, rel), content: buf.Bytes()})
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("render templates: %w", err)
	}
	return files, nil
}

// renderConfig renders the templates and, unless dryRun, writes them and checks the
// result with nginx -t, rolling every file back if the check fails.
func (c *cli) renderConfig(dryRun, noTest bool) (*renderResult, error) {
	for name, msg := range unsupportedSettings {
		if os.Getenv(name) != "" {
			c.warn("%s", msg)
		}
	}
	files, err := c.renderTemplates()
	if err != nil {
		return nil, err
	}
	for _, f := range files {
		fi, err := os.Stat(f.Path)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			f.isNew, f.Changed, f.mode = true, true, 0o644
		case err != nil:
			return nil, err
		default:
			if f.old, err = os.ReadFile(f.Path); err != nil {
				return nil, err
			}
			f.mode = fi.Mode().Perm()
			f.Changed = !bytes.Equal(f.old, f.content)
		}
		if dryRun && f.Changed && !f.isNew {
			f.Diff, err = difflib.GetUnifiedDiffString(difflib.UnifiedDiff{
				A: difflib.SplitLines(string(f.old)), B: difflib.SplitLines(string(f.content)),
				FromFile: f.Path, ToFile: f.Path + " (rendered)", Context: 3,
			})
			if err != nil {
				return nil, err
			}
		}
	}
	res := &renderResult{Files: files}
	if dryRun {
		return res, nil
	}

	var written []*renderedFile
	for _, f := range files {
		if !f.Changed {
			continue
		}
		if err := writeAtomic(f.Path, f.content, f.mode); err != nil {
			rollback(written)
			return nil, err
		}
		written = append(written, f)
	}

	if noTest {
		c.warn("skipped nginx -t (--no-test)")
		return res, nil
	}
	nginx, err := exec.LookPath(c.nginx)
	if err != nil {
		c.warn("skipped nginx -t: %s not found", c.nginx)
		return res, nil
	}
	if out, err := c.nginxTest(nginx); err != nil {
		if rerr := rollback(written); rerr != nil {
			return nil, fmt.Errorf("nginx -t failed and restoring the previous config failed too: %v\n%s", rerr, out)
		}
		return nil, exitErr{exitInvalid, fmt.Errorf("nginx -t failed; previous config restored:\n%s", strings.TrimSpace(string(out)))}
	}
	res.Tested = true
	return res, nil
}

func (c *cli) nginxConf() string { return filepath.Join(c.configRoot, "nginx", "nginx.conf") }

// nginxTest runs nginx -t against the rendered config and returns its output.
func (c *cli) nginxTest(nginx string) ([]byte, error) {
	return exec.Command(nginx, "-t", "-c", c.nginxConf()).CombinedOutput()
}

// writeAtomic writes data to a temporary file next to path and renames it over path.
func writeAtomic(path string, data []byte, mode fs.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // no-op after a successful rename
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmp.Name(), mode); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// rollback restores written files to their previous content and removes new ones.
func rollback(files []*renderedFile) error {
	var errs []error
	for _, f := range files {
		if f.isNew {
			errs = append(errs, os.Remove(f.Path))
		} else {
			errs = append(errs, writeAtomic(f.Path, f.old, f.mode))
		}
	}
	return errors.Join(errs...)
}
