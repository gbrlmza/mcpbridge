package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"github.com/spf13/pflag"
)

// Argument kinds a schema property can map to.
const (
	kindString = "string"
	kindInt    = "integer"
	kindNumber = "number"
	kindBool   = "boolean"
	kindArray  = "array" // array of scalars: repeatable flag
	kindJSON   = "json"  // anything else: JSON string
)

// reservedFlags are used by tool commands themselves or globally.
var reservedFlags = []string{"json", "raw", "jq", "no-spill", "help", "login", "timeout", "servers", "manifest"}

// argSpec describes how one input schema property maps to a flag.
type argSpec struct {
	Prop     string
	Flag     string
	Kind     string
	ItemKind string // for kindArray
	Desc     string
	Required bool
	Enum     []string
	Default  any
}

// specsFromSchema maps the top-level properties of a JSON schema to flags.
func specsFromSchema(schema any) []argSpec {
	obj, _ := toMap(schema)
	props, _ := toMap(obj["properties"])
	required := map[string]bool{}
	if req, ok := obj["required"].([]any); ok {
		for _, r := range req {
			if s, ok := r.(string); ok {
				required[s] = true
			}
		}
	}
	names := make([]string, 0, len(props))
	for n := range props {
		names = append(names, n)
	}
	sort.Strings(names)

	used := map[string]bool{}
	specs := make([]argSpec, 0, len(names))
	for _, name := range names {
		p, _ := toMap(props[name])
		s := argSpec{
			Prop:     name,
			Required: required[name],
			Default:  p["default"],
		}
		s.Desc, _ = p["description"].(string)
		if s.Desc == "" {
			s.Desc, _ = p["title"].(string)
		}
		s.Kind, s.ItemKind = kindOf(p)
		enumSrc := p
		if b := nonNullBranch(p); b != nil {
			enumSrc = b
		}
		if enum, ok := enumSrc["enum"].([]any); ok {
			for _, e := range enum {
				s.Enum = append(s.Enum, fmt.Sprint(e))
			}
		}
		flag := kebab(name)
		if slices.Contains(reservedFlags, flag) || used[flag] || flag == "" {
			flag = "arg-" + flag
		}
		for used[flag] {
			flag += "-"
		}
		used[flag] = true
		s.Flag = flag
		specs = append(specs, s)
	}
	return specs
}

// nonNullBranch returns the only non-null branch of an anyOf/oneOf, if any.
func nonNullBranch(p map[string]any) map[string]any {
	for _, key := range []string{"anyOf", "oneOf"} {
		branches, ok := p[key].([]any)
		if !ok {
			continue
		}
		var keep []map[string]any
		for _, b := range branches {
			if bm, ok := toMap(b); ok && bm["type"] != "null" {
				keep = append(keep, bm)
			}
		}
		if len(keep) == 1 {
			return keep[0]
		}
	}
	return nil
}

func kindOf(p map[string]any) (kind, item string) {
	if b := nonNullBranch(p); b != nil {
		return kindOf(b)
	}
	t := schemaType(p)
	switch t {
	case "string", "":
		if t == "" && p["enum"] == nil {
			return kindJSON, ""
		}
		return kindString, ""
	case "integer":
		return kindInt, ""
	case "number":
		return kindNumber, ""
	case "boolean":
		return kindBool, ""
	case "array":
		items, _ := toMap(p["items"])
		switch it := schemaType(items); it {
		case "string", "integer", "number", "boolean":
			return kindArray, it
		}
		return kindJSON, ""
	}
	return kindJSON, ""
}

// schemaType returns the single non-null type of a schema, or "".
func schemaType(p map[string]any) string {
	switch t := p["type"].(type) {
	case string:
		return t
	case []any:
		var types []string
		for _, x := range t {
			if s, ok := x.(string); ok && s != "null" {
				types = append(types, s)
			}
		}
		if len(types) == 1 {
			return types[0]
		}
	}
	return ""
}

func (s argSpec) usage() string {
	var b strings.Builder
	b.WriteString(firstLine(s.Desc))
	var extra []string
	if s.Required {
		extra = append(extra, "required")
	}
	if len(s.Enum) > 0 {
		extra = append(extra, "one of: "+strings.Join(s.Enum, ", "))
	}
	switch s.Kind {
	case kindJSON:
		extra = append(extra, "JSON value")
	case kindArray:
		extra = append(extra, "repeatable")
	}
	if s.Default != nil {
		extra = append(extra, fmt.Sprintf("server default: %v", s.Default))
	}
	if len(extra) > 0 {
		if b.Len() > 0 {
			b.WriteString(" ")
		}
		b.WriteString("(" + strings.Join(extra, "; ") + ")")
	}
	return b.String()
}

// registerFlags adds one flag per spec. Defaults are left to the server, so
// only flags the caller sets are sent.
func registerFlags(fs *pflag.FlagSet, specs []argSpec) {
	for _, s := range specs {
		switch s.Kind {
		case kindString:
			fs.String(s.Flag, "", s.usage())
		case kindInt:
			fs.Int64(s.Flag, 0, s.usage())
		case kindNumber:
			fs.Float64(s.Flag, 0, s.usage())
		case kindBool:
			fs.Bool(s.Flag, false, s.usage())
		case kindArray:
			fs.StringArray(s.Flag, nil, s.usage())
		default:
			fs.String(s.Flag, "", s.usage())
		}
	}
}

// collectArgs builds tool arguments from --json (applied first) and the
// flags the caller explicitly set.
func collectArgs(fs *pflag.FlagSet, specs []argSpec, jsonArg string, stdin io.Reader) (map[string]any, error) {
	r := &argReader{stdin: stdin}
	args, err := parseJSONArg(jsonArg, r)
	if err != nil {
		return nil, err
	}
	for _, s := range specs {
		f := fs.Lookup(s.Flag)
		if f == nil || !f.Changed {
			continue
		}
		v, err := flagValue(fs, s, r)
		if err != nil {
			return nil, fmt.Errorf("--%s: %w", s.Flag, err)
		}
		args[s.Prop] = v
	}
	var missing []string
	for _, s := range specs {
		if _, ok := args[s.Prop]; s.Required && !ok {
			missing = append(missing, "--"+s.Flag)
		}
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("missing required flags: %s", strings.Join(missing, ", "))
	}
	return args, nil
}

func flagValue(fs *pflag.FlagSet, s argSpec, r *argReader) (any, error) {
	switch s.Kind {
	case kindString:
		v, _ := fs.GetString(s.Flag)
		v, err := r.resolve("--"+s.Flag, v)
		if err != nil {
			return nil, err
		}
		if len(s.Enum) > 0 && !slices.Contains(s.Enum, v) {
			return nil, fmt.Errorf("%q is not one of: %s", v, strings.Join(s.Enum, ", "))
		}
		return v, nil
	case kindInt:
		return fs.GetInt64(s.Flag)
	case kindNumber:
		return fs.GetFloat64(s.Flag)
	case kindBool:
		return fs.GetBool(s.Flag)
	case kindArray:
		raw, _ := fs.GetStringArray(s.Flag)
		out := make([]any, 0, len(raw))
		for _, r := range raw {
			for _, part := range splitList(r, s.ItemKind != "string") {
				v, err := scalar(s.ItemKind, part)
				if err != nil {
					return nil, err
				}
				out = append(out, v)
			}
		}
		return out, nil
	default:
		raw, _ := fs.GetString(s.Flag)
		raw, err := r.resolve("--"+s.Flag, raw)
		if err != nil {
			return nil, err
		}
		var v any
		if err := json.Unmarshal([]byte(raw), &v); err != nil {
			// Bare strings are accepted for convenience (e.g. union types).
			return raw, nil
		}
		return v, nil
	}
}

// splitList expands a JSON array value, and with commas set also lets
// --ids 1,2 behave like --ids 1 --ids 2. Strings are not comma-split since
// they may legitimately contain commas.
func splitList(s string, commas bool) []string {
	if strings.HasPrefix(strings.TrimSpace(s), "[") {
		var arr []any
		if json.Unmarshal([]byte(s), &arr) == nil {
			out := make([]string, len(arr))
			for i, a := range arr {
				out[i] = fmt.Sprint(a)
			}
			return out
		}
	}
	if !commas {
		return []string{s}
	}
	return strings.Split(s, ",")
}

func scalar(kind, s string) (any, error) {
	switch kind {
	case "integer":
		return strconv.ParseInt(strings.TrimSpace(s), 10, 64)
	case "number":
		return strconv.ParseFloat(strings.TrimSpace(s), 64)
	case "boolean":
		return strconv.ParseBool(strings.TrimSpace(s))
	}
	return s, nil
}

// argReader resolves @file and @- flag values. Stdin can feed only one flag
// per call.
type argReader struct {
	stdin     io.Reader
	stdinFlag string
}

// resolve returns v unchanged unless it starts with @: @- reads stdin, @path
// reads a file and @@text is the literal @text. One trailing newline is
// dropped from read values so heredocs and editors don't leak into them.
func (r *argReader) resolve(flag, v string) (string, error) {
	if !strings.HasPrefix(v, "@") {
		return v, nil
	}
	if strings.HasPrefix(v, "@@") {
		return v[1:], nil
	}
	var data []byte
	var err error
	if v == "@-" {
		if r.stdinFlag != "" {
			return "", fmt.Errorf("stdin is already used by %s", r.stdinFlag)
		}
		r.stdinFlag = flag
		if r.stdin == nil {
			return "", fmt.Errorf("no stdin available")
		}
		data, err = io.ReadAll(r.stdin)
	} else {
		data, err = os.ReadFile(v[1:])
	}
	if err != nil {
		return "", fmt.Errorf("%w (use @@ for a value that starts with a literal @)", err)
	}
	s := strings.TrimSuffix(string(data), "\n")
	return strings.TrimSuffix(s, "\r"), nil
}

// parseJSONArg parses --json: inline JSON, @file, or @- for stdin.
func parseJSONArg(arg string, r *argReader) (map[string]any, error) {
	args := map[string]any{}
	if arg == "" {
		return args, nil
	}
	data, err := r.resolve("--json", arg)
	if err != nil {
		return nil, fmt.Errorf("--json: %w", err)
	}
	if err := json.Unmarshal([]byte(data), &args); err != nil {
		return nil, fmt.Errorf("--json must be a JSON object: %w", err)
	}
	if args == nil {
		args = map[string]any{}
	}
	return args, nil
}

func toMap(v any) (map[string]any, bool) {
	switch m := v.(type) {
	case map[string]any:
		return m, true
	case nil:
		return nil, false
	default:
		// Schemas may arrive as typed values (e.g. *jsonschema.Schema).
		data, err := json.Marshal(v)
		if err != nil {
			return nil, false
		}
		var out map[string]any
		if json.Unmarshal(data, &out) != nil {
			return nil, false
		}
		return out, true
	}
}

// kebab converts camelCase / snake_case to kebab-case.
func kebab(s string) string {
	var b strings.Builder
	runes := []rune(s)
	for i, r := range runes {
		switch {
		case r == '_' || r == ' ' || r == '.':
			b.WriteRune('-')
		case unicode.IsUpper(r):
			if i > 0 && (unicode.IsLower(runes[i-1]) || unicode.IsDigit(runes[i-1]) ||
				(i+1 < len(runes) && unicode.IsLower(runes[i+1]) && unicode.IsUpper(runes[i-1]))) {
				b.WriteRune('-')
			}
			b.WriteRune(unicode.ToLower(r))
		default:
			b.WriteRune(r)
		}
	}
	return strings.Trim(b.String(), "-")
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	return strings.TrimSpace(s)
}
