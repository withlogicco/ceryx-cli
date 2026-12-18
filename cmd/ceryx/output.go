package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"text/tabwriter"
)

const (
	outputText = "text"
	outputJSON = "json"
)

// column is a table column: a header and a dotted path into each row object.
type column struct{ header, path string }

var (
	routeColumns = []column{{"SOURCE", "source"}, {"TARGET", "target"}, {"MODE", "settings.mode"}, {"ENFORCE_HTTPS", "settings.enforce_https"}}
	certColumns  = []column{{"DOMAIN", "domain"}, {"HAS_CHAIN", "has_chain"}, {"EXPIRES_AT", "meta.expires_at"}, {"VENDOR", "meta.vendor"}}
)

func validOutput(o string) error {
	if o != outputText && o != outputJSON {
		return usageError{fmt.Errorf("invalid output %q: must be text or json", o)}
	}
	return nil
}

func (c *cli) jsonOutput() bool { return c.output == outputJSON }

// print writes v as JSON in json mode, otherwise calls text.
func (c *cli) print(v any, text func(w io.Writer) error) error {
	if c.jsonOutput() {
		return writeJSON(c.stdout, v)
	}
	return text(c.stdout)
}

// printAPI prints an API response body. In json mode it is re-encoded: the server
// emits keys in random order and escapes slashes, so decoding and encoding gives
// sorted keys and readable URLs. In text mode lists become a table with cols and
// objects become flattened key/value lines.
func (c *cli) printAPI(data []byte, cols []column) error {
	if data = bytes.TrimSpace(data); len(data) == 0 {
		return nil
	}
	v, err := decodeJSON(data)
	if err != nil {
		_, err = fmt.Fprintf(c.stdout, "%s\n", data)
		return err
	}
	if c.jsonOutput() {
		return writeJSON(c.stdout, v)
	}
	switch v := v.(type) {
	case []any:
		if cols != nil {
			return printTable(c.stdout, cols, v)
		}
	case map[string]any:
		return printObject(c.stdout, v)
	}
	return writeJSON(c.stdout, v)
}

func decodeJSON(data []byte) (any, error) {
	var v any
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber() // keep big integers exact
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	return v, nil
}

func writeJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func newTabWriter(w io.Writer) *tabwriter.Writer { return tabwriter.NewWriter(w, 0, 0, 2, ' ', 0) }

func printTable(w io.Writer, cols []column, rows []any) error {
	tw := newTabWriter(w)
	headers := make([]string, len(cols))
	for i, col := range cols {
		headers[i] = col.header
	}
	fmt.Fprintln(tw, strings.Join(headers, "\t"))
	for _, row := range rows {
		cells := make([]string, len(cols))
		for i, col := range cols {
			if v := lookup(row, col.path); v != nil {
				cells[i] = scalar(v)
			}
		}
		fmt.Fprintln(tw, strings.Join(cells, "\t"))
	}
	return tw.Flush()
}

// lookup follows a dotted path through nested objects; missing keys give nil.
func lookup(v any, path string) any {
	for _, key := range strings.Split(path, ".") {
		m, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		v = m[key]
	}
	return v
}

// printObject prints sorted, dot-flattened "key  value" lines; null prints as "-".
func printObject(w io.Writer, obj map[string]any) error {
	flat := map[string]string{}
	flatten("", obj, flat)
	keys := make([]string, 0, len(flat))
	for k := range flat {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	tw := newTabWriter(w)
	for _, k := range keys {
		fmt.Fprintf(tw, "%s\t%s\n", k, flat[k])
	}
	return tw.Flush()
}

func flatten(prefix string, obj map[string]any, out map[string]string) {
	for k, v := range obj {
		if m, ok := v.(map[string]any); ok && len(m) > 0 {
			flatten(prefix+k+".", m, out)
			continue
		}
		if v == nil {
			out[prefix+k] = "-"
		} else {
			out[prefix+k] = scalar(v)
		}
	}
}

func scalar(v any) string {
	switch v := v.(type) {
	case string:
		return v
	case json.Number:
		return v.String()
	case bool:
		return strconv.FormatBool(v)
	case nil:
		return ""
	}
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.Encode(v)
	return strings.TrimSpace(b.String())
}

// printError writes err to stderr: "error: msg" in text mode, a JSON object in json mode.
func (c *cli) printError(err error, code int) {
	if c.jsonOutput() {
		enc := json.NewEncoder(c.stderr)
		enc.SetEscapeHTML(false)
		enc.Encode(struct {
			Error string `json:"error"`
			Code  int    `json:"code"`
		}{err.Error(), code})
		return
	}
	fmt.Fprintln(c.stderr, "error:", err)
}
