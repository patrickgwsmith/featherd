package main

import (
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
)

const usage = `usage: featherd [options]
       featherd rehash [options] FILE...   (see featherd rehash -h)

  --addr ADDR              listen address (default 127.0.0.1:8333)
  --dir DIR                directory holding one sqlite database per bucket (default data)
  --max-object-bytes N     maximum object size in bytes (default 20971520)
  -h, --help               show this help

environment:
  FEATHERD_AUTH               required; "sigv4" or "none"
  FEATHERD_AUTH=sigv4         require every request to be signed (SigV4) with
                              FEATHERD_ACCESS_KEY_ID and
                              FEATHERD_SECRET_ACCESS_KEY, which must be set
  FEATHERD_AUTH=none          serve every request without authentication
`

type options struct {
	addr           string
	dir            string
	maxObjectBytes int64
	help           bool
}

// flagSpec describes one GNU-style option: boolean if flag != nil, or taking
// a non-empty value if set != nil.
type flagSpec struct {
	long  string
	short rune
	flag  *bool
	set   func(string) error
}

func setString(dst *string) func(string) error {
	return func(v string) error {
		*dst = v
		return nil
	}
}

// parseFlags parses GNU-style options: long options take two dashes and a
// value as --name=value or --name value; a single dash introduces a cluster
// of one-letter boolean options, so -abc means -a -b -c; "--" stops option
// parsing.
func parseFlags(args []string, allowPositional bool, specs []flagSpec) ([]string, error) {
	byLong := make(map[string]flagSpec, len(specs))
	byShort := make(map[rune]flagSpec, len(specs))
	for _, s := range specs {
		byLong[s.long] = s
		if s.short != 0 {
			byShort[s.short] = s
		}
	}
	var positional []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--":
			rest := args[i+1:]
			if !allowPositional && len(rest) > 0 {
				return nil, fmt.Errorf("unexpected argument %q", rest[0])
			}
			return append(positional, rest...), nil
		case strings.HasPrefix(arg, "--"):
			name, value, hasValue := strings.Cut(arg[2:], "=")
			spec, ok := byLong[name]
			if !ok {
				return nil, fmt.Errorf("unknown option --%s", name)
			}
			if spec.flag != nil {
				if hasValue {
					return nil, fmt.Errorf("option --%s does not take a value", name)
				}
				*spec.flag = true
				continue
			}
			if !hasValue {
				if i+1 >= len(args) {
					return nil, fmt.Errorf("option --%s requires a value", name)
				}
				i++
				value = args[i]
			}
			if value == "" {
				return nil, fmt.Errorf("option --%s requires a non-empty value", name)
			}
			if err := spec.set(value); err != nil {
				return nil, err
			}
		case strings.HasPrefix(arg, "-") && arg != "-":
			for _, c := range arg[1:] {
				spec, ok := byShort[c]
				if !ok || spec.flag == nil {
					return nil, fmt.Errorf("unknown option -%c", c)
				}
				*spec.flag = true
			}
		default:
			if !allowPositional {
				return nil, fmt.Errorf("unexpected argument %q", arg)
			}
			positional = append(positional, arg)
		}
	}
	return positional, nil
}

func parseArgs(args []string) (options, error) {
	opts := options{addr: "127.0.0.1:8333", dir: "data", maxObjectBytes: defaultMaxObjectBytes}
	_, err := parseFlags(args, false, []flagSpec{
		{long: "addr", set: setString(&opts.addr)},
		{long: "dir", set: setString(&opts.dir)},
		{long: "max-object-bytes", set: func(v string) error {
			n, err := strconv.ParseInt(v, 10, 64)
			if err != nil || n <= 0 {
				return fmt.Errorf("option --max-object-bytes needs a positive integer, got %q", v)
			}
			opts.maxObjectBytes = n
			return nil
		}},
		{long: "help", short: 'h', flag: &opts.help},
	})
	return opts, err
}

func main() {
	if len(os.Args) > 1 && os.Args[1] == "rehash" {
		os.Exit(runRehash(os.Args[2:], os.Stdout, os.Stderr))
	}
	opts, err := parseArgs(os.Args[1:])
	if err != nil {
		fmt.Fprintf(os.Stderr, "featherd: %v\n\n%s", err, usage)
		os.Exit(2)
	}
	if opts.help {
		fmt.Print(usage)
		return
	}
	auth, err := authFromEnv(os.Getenv)
	if err != nil {
		fmt.Fprintf(os.Stderr, "featherd: %v\n", err)
		os.Exit(2)
	}

	dir, err := OpenDir(opts.dir, opts.maxObjectBytes)
	if err != nil {
		panic(err)
	}
	defer dir.Close()

	handler := newHandler(dir)
	if auth != nil {
		handler = auth.wrap(handler)
		fmt.Printf("featherd: requests must be signed (SigV4) with access key %s\n", auth.accessKeyID)
	} else {
		fmt.Printf("featherd: no authentication (%s=%s): anyone who can reach %s can read and write every object\n", authEnvMode, authModeNone, opts.addr)
	}
	fmt.Printf("featherd listening on http://%s using %s/<bucket>.sqlite3\n", opts.addr, opts.dir)
	panic(http.ListenAndServe(opts.addr, handler))
}
