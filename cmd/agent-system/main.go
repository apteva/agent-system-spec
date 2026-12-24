// Command agent-system checks agent system files and tests runtimes.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"

	spec "github.com/apteva/agent-system-spec"
	"github.com/apteva/agent-system-spec/conformance"
	"github.com/apteva/agent-system-spec/runtimes/apteva"
	"github.com/apteva/agent-system-spec/runtimes/hermes"
	"github.com/apteva/agent-system-spec/runtimes/openclaw"
)

const usage = `agent-system check FILE...                               check documents
agent-system compare SYSTEM [LOCAL] RUNTIME              say what a runtime cannot do for a system
agent-system build -runtime NAME -dir DIR SYSTEM LOCAL   write the files for a runtime
agent-system test -runtime NAME [SYSTEM...]              test a runtime, or a system on it
`

// runtime is one adapter.
type runtime struct {
	build  func(spec.System, spec.Local, string) (map[string][]byte, error)
	driver func(command string) conformance.Driver
}

var runtimes = map[string]runtime{
	"apteva":   {apteva.Build, func(c string) conformance.Driver { return &apteva.Driver{Command: c} }},
	"hermes":   {hermes.Build, func(c string) conformance.Driver { return &hermes.Driver{Command: c} }},
	"openclaw": {openclaw.Build, func(c string) conformance.Driver { return &openclaw.Driver{Command: c} }},
}

func main() {
	if len(os.Args) < 2 {
		fmt.Print(usage)
		os.Exit(2)
	}
	err := errors.New("unknown command\n" + usage)
	switch args := os.Args[2:]; os.Args[1] {
	case "check":
		err = check(args)
	case "compare":
		err = compare(args)
	case "build":
		err = build(args)
	case "test":
		err = test(args)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func read[T any](name string, parse func([]byte) (T, error)) (T, error) {
	b, err := os.ReadFile(name)
	if err != nil {
		var none T
		return none, err
	}
	v, err := parse(b)
	if err != nil {
		err = fmt.Errorf("%s: %w", name, err)
	}
	return v, err
}

func check(names []string) error {
	var all []error
	for _, name := range names {
		var err error
		switch {
		case strings.Contains(name, ".quality."):
			var sys spec.System
			if sys, err = read(strings.Replace(name, ".quality.", ".system.", 1), spec.Parse); err == nil {
				_, err = read(name, sys.ParseQuality)
			}
		case strings.Contains(name, ".local."):
			_, err = read(name, spec.ParseLocal)
		case filepath.Base(name) == "runtime.yaml":
			_, err = read(name, spec.ParseRuntime)
		default:
			_, err = read(name, spec.Parse)
		}
		if err == nil {
			fmt.Println(name, "ok")
		}
		all = append(all, err)
	}
	return errors.Join(all...)
}

func compare(names []string) error {
	if len(names) < 2 || len(names) > 3 {
		return errors.New(usage)
	}
	t, err := read(names[0], spec.Parse)
	if err != nil {
		return err
	}
	var l spec.Local
	if len(names) == 3 {
		if l, err = read(names[1], spec.ParseLocal); err != nil {
			return err
		}
	}
	r, err := read(names[len(names)-1], spec.ParseRuntime)
	if err != nil {
		return err
	}
	found := r.Compare(t, l)
	if len(found) == 0 {
		fmt.Printf("%s runs this system exactly.\n", r.Name)
	}
	for _, f := range found {
		if !f.Blocks {
			fmt.Println("note:", f)
		}
	}
	return spec.Blocked(found)
}

func build(args []string) error {
	f := flag.NewFlagSet("build", flag.ExitOnError)
	name, dir := f.String("runtime", "", "apteva, hermes or openclaw"), f.String("dir", "", "new folder")
	_ = f.Parse(args)
	r, ok := runtimes[*name]
	if f.NArg() != 2 || *dir == "" || !ok {
		return errors.New(usage)
	}
	t, err := read(f.Arg(0), spec.Parse)
	if err != nil {
		return err
	}
	l, err := read(f.Arg(1), spec.ParseLocal)
	if err != nil {
		return err
	}
	if t, err = t.Resolve(l); err != nil {
		return err
	}
	full, err := filepath.Abs(*dir)
	if err != nil {
		return err
	}
	if _, err := os.Stat(full); err == nil {
		return fmt.Errorf("%s exists already", full)
	}
	files, err := r.build(t, l, full)
	if err != nil {
		return err
	}
	for name, b := range files {
		p := filepath.Join(full, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			return err
		}
		if err := os.WriteFile(p, b, 0o600); err != nil {
			return err
		}
	}
	fmt.Println(full)
	return nil
}

func test(args []string) error {
	f := flag.NewFlagSet("test", flag.ExitOnError)
	name, command := f.String("runtime", "", "apteva, hermes or openclaw"), f.String("command", "", "program of the runtime")
	only, dir := f.String("run", "", "only cases that match this pattern"), f.String("dir", "", "keep the files of each case here")
	parallel, verbose := f.Int("parallel", 2, "cases at the same time"), f.Bool("v", false, "show what the model saw")
	slow := f.Float64("slow", 1, "multiply all time limits, for a busy computer")
	asJSON := f.Bool("json", false, "print the results as JSON")
	model := f.String("model", "", "a real model decides instead of the scripts. Its key is in AGENT_SYSTEM_MODEL_KEY")
	modelURL := f.String("model-url", "https://api.openai.com/v1", "address with the OpenAI chat completions protocol")
	session := f.String("model-session-header", "", "header for a stable session id, if the model service needs one")
	stdin := f.Bool("model-key-stdin", false, "read the key of the model from standard input, so that no agent with a terminal can find it")
	full := f.Bool("full", false, "leave the runtime as it comes, with its own tools and memory. This compares runtimes and does not test the rules")
	params := map[string]any{}
	f.Func("set", "parameter=value, for text parameters", func(s string) error {
		k, v, ok := strings.Cut(s, "=")
		if !ok {
			return errors.New("use name=value")
		}
		params[k] = v
		return nil
	})
	_ = f.Parse(args)
	r, ok := runtimes[*name]
	if !ok {
		return fmt.Errorf("unknown runtime %q", *name)
	}
	pattern, err := regexp.Compile(*only)
	if err != nil {
		return err
	}
	var cases []conformance.Case
	if f.NArg() == 0 {
		if cases, err = conformance.Cases(); err != nil {
			return err
		}
	}
	for _, name := range f.Args() {
		a, err := os.ReadFile(name)
		if err != nil {
			return err
		}
		b, err := os.ReadFile(strings.Replace(name, ".system.", ".quality.", 1))
		if err != nil {
			return err
		}
		list, err := conformance.Load(strings.TrimSuffix(filepath.Base(name), ".system.yaml"), a, b)
		if err != nil {
			return err
		}
		cases = append(cases, list...)
	}
	var real *conformance.Real
	if *full && *model == "" {
		return errors.New("the scripts only know the listed tools, so -full needs a -model")
	}
	if *model != "" {
		if f.NArg() == 0 {
			return errors.New("the cases of the specification test the runtime and need no model. Name an agent system file")
		}
		real = &conformance.Real{URL: *modelURL, Name: *model, Key: os.Getenv("AGENT_SYSTEM_MODEL_KEY"), SessionHeader: *session}
		_ = os.Unsetenv("AGENT_SYSTEM_MODEL_KEY") // The runtime does not need it.
		if *stdin {
			b, err := io.ReadAll(io.LimitReader(os.Stdin, 1<<16))
			if err != nil {
				return err
			}
			real.Key = strings.TrimSpace(string(b))
		}
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	var (
		wg      sync.WaitGroup
		mu      sync.Mutex
		results []conformance.Result
		slots   = make(chan struct{}, max(1, *parallel))
		failed  int
	)
	for _, c := range cases {
		if !pattern.MatchString(c.Name) {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			slots <- struct{}{}
			defer func() { <-slots }()
			o := conformance.Options{Parameters: params, Slow: *slow, Real: real, Full: *full}
			if *dir != "" {
				full, _ := filepath.Abs(*dir)
				o.Dir = filepath.Join(full, strings.ReplaceAll(c.Name, "/", "-"))
				_ = os.MkdirAll(o.Dir, 0o700)
			}
			d := r.driver(*command)
			res := conformance.Run(ctx, d, c, o)
			_ = d.Close()
			mu.Lock()
			defer mu.Unlock()
			results = append(results, res)
			if res.Status == conformance.Failed {
				failed++
			}
			if !*asJSON {
				fmt.Printf("%-12s %-28s %6s  %s\n", res.Status, res.Case, res.Took.Round(100*time.Millisecond), res.Detail)
				if res.Usage != nil {
					fmt.Printf("%-12s answered after %s with %s\n", "", res.Answered.Round(100*time.Millisecond), res.Usage)
				}
			}
			if *verbose {
				fmt.Fprintln(os.Stderr, res.Log)
			}
		}()
	}
	wg.Wait()
	if *asJSON {
		b, _ := json.MarshalIndent(results, "", "  ")
		fmt.Println(string(b))
	}
	if failed > 0 {
		return fmt.Errorf("%d of %d cases failed", failed, len(results))
	}
	return nil
}
