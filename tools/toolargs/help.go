package toolargs

import (
	"bytes"
	"reflect"
	"runtime"

	goflags "github.com/jessevdk/go-flags"
)

// GoFlagsValueFlags inspects a go-flags option struct and returns the set of
// short ("-x") and long ("--name") flags that consume a separate argument value.
func GoFlagsValueFlags(data any) map[string]bool {
	parser := goflags.NewParser(data, goflags.None)
	return goFlagsValueFlags(parser)
}

func goFlagsValueFlags(parser *goflags.Parser) map[string]bool {
	out := make(map[string]bool)
	walkGoFlagsOptions(parser.Groups(), func(opt *goflags.Option) {
		if isGoFlagsBoolType(opt.Field().Type) {
			return
		}
		if opt.ShortName != 0 {
			out["-"+string(opt.ShortName)] = true
		}
		if opt.LongName != "" {
			out["--"+opt.LongName] = true
		}
	})
	return out
}

// GoFlagsParser is a go-flags parser whose ParseArgs shields POSIX device paths
// used as flag values from Windows-style slash option detection.
type GoFlagsParser struct {
	*goflags.Parser
}

// ParseArgs parses args after attaching slash-prefixed values to their value-
// taking flags on Windows. go-flags treats every token starting with '/' as an
// option there, which would otherwise reject values such as /dev/stderr or
// /dev/fd/N before the tool can interpret them. Attached values keep their
// exact spelling for both short and long options.
func (p *GoFlagsParser) ParseArgs(args []string) ([]string, error) {
	return p.Parser.ParseArgs(shieldWindowsPathValues(p.Parser, args))
}

func shieldWindowsPathValues(parser *goflags.Parser, args []string) []string {
	if runtime.GOOS != "windows" || len(args) == 0 {
		return args
	}
	valueFlags := goFlagsValueFlags(parser)
	out := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			out = append(out, args[i:]...)
			break
		}
		if valueFlags[arg] && i+1 < len(args) && len(args[i+1]) > 1 && args[i+1][0] == '/' {
			out = append(out, arg+"="+args[i+1])
			i++
			continue
		}
		out = append(out, arg)
	}
	return out
}

// GoFlagsBoolShortFlags inspects a go-flags option struct and returns the set
// of single-character short flags that do not consume a separate value,
// including the built-in -h help flag unless the struct overrides short 'h'.
func GoFlagsBoolShortFlags(data any) map[rune]bool {
	parser := goflags.NewParser(data, goflags.None)
	out := make(map[rune]bool)
	hasShortH := false
	walkGoFlagsOptions(parser.Groups(), func(opt *goflags.Option) {
		if opt.ShortName == 'h' {
			hasShortH = true
		}
		if opt.ShortName != 0 && isGoFlagsBoolType(opt.Field().Type) {
			out[opt.ShortName] = true
		}
	})
	if !hasShortH {
		out['h'] = true
	}
	return out
}

func walkGoFlagsOptions(groups []*goflags.Group, visit func(*goflags.Option)) {
	for _, g := range groups {
		for _, opt := range g.Options() {
			visit(opt)
		}
		walkGoFlagsOptions(g.Groups(), visit)
	}
}

func isGoFlagsBoolType(tp reflect.Type) bool {
	for {
		switch tp.Kind() {
		case reflect.Slice, reflect.Pointer:
			tp = tp.Elem()
		case reflect.Bool:
			return true
		case reflect.Func:
			return tp.NumIn() == 0
		default:
			return false
		}
	}
}

// NewGoFlagsParser returns the parser shared by a scanner's runtime argument
// handling and generated help. Keeping both paths on the same options struct
// prevents the CLI documentation from drifting away from accepted flags.
func NewGoFlagsParser(name string, data any) *GoFlagsParser {
	parser := goflags.NewParser(data, goflags.Default&^goflags.PrintErrors)
	parser.Name = name
	parser.Usage = "[OPTIONS]"
	return &GoFlagsParser{Parser: parser}
}

// GoFlagsHelp renders help directly from go-flags struct tags.
func GoFlagsHelp(name string, data any) string {
	parser := NewGoFlagsParser(name, data)
	if _, err := parser.ParseArgs([]string{"-h"}); err != nil {
		if flagsErr, ok := err.(*goflags.Error); ok && flagsErr.Type == goflags.ErrHelp {
			return flagsErr.Error()
		}
	}

	var buf bytes.Buffer
	parser.WriteHelp(&buf)
	return buf.String()
}
