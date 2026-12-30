package main

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"strings"

	"go-lua-ds/vm"
)

const versionString = "Lua 5.5.1  Copyright (C) 1994-2026 Lua.org, PUC-Rio"

type actionKind int

const (
	actEval actionKind = iota
	actRequire
	actVersion
)

type action struct {
	kind actionKind
	text string
}

func usage(prog string) {
	fmt.Fprintf(os.Stderr, "usage: %s [options] [script [args]]\n"+
		"Available options are:\n"+
		"  -e stat   execute string 'stat'\n"+
		"  -i        enter interactive mode after executing 'script'\n"+
		"  -l name   require library 'name' into global 'name'\n"+
		"  -v        show version information\n"+
		"  -W        turn warnings on\n"+
		"  -E        ignore environment variables\n"+
		"  --        stop handling options\n"+
		"  -         stop handling options and execute stdin\n", prog)
}

func main() {
	prog := "lua"
	if len(os.Args) > 0 {
		prog = os.Args[0]
	}
	if fc, err := os.ReadFile(prog); err == nil {
		_ = fc
	}
	argv := os.Args
	interactive := false
	stdinScript := false
	noEnv := false
	var actions []action
	scriptPos := -1
	i := 1
	for i < len(argv) {
		a := argv[i]
		if a == "--" {
			i++
			if i < len(argv) {
				scriptPos = i
			}
			break
		}
		if a == "-" {
			stdinScript = true
			scriptPos = i
			i++
			break
		}
		if !strings.HasPrefix(a, "-") || a == "" {
			scriptPos = i
			break
		}
		switch a {
		case "-e":
			if i+1 >= len(argv) {
				usage(prog)
				os.Exit(1)
			}
			actions = append(actions, action{kind: actEval, text: argv[i+1]})
			i += 2
		case "-l":
			if i+1 >= len(argv) {
				usage(prog)
				os.Exit(1)
			}
			actions = append(actions, action{kind: actRequire, text: argv[i+1]})
			i += 2
		case "-v":
			actions = append(actions, action{kind: actVersion})
			i++
		case "-i":
			interactive = true
			i++
		case "-W":
			i++
		case "-E":
			noEnv = true
			i++
		default:
			usage(prog)
			os.Exit(1)
		}
	}
	_ = noEnv

	s := luavm.NewState()
	// Build the arg table.
	argTable := luavm.NewTable()
	if scriptPos >= 0 {
		for j := 0; j < len(argv); j++ {
			argTable.RawSetInt(int64(j-scriptPos), luavm.StringValue(argv[j]))
		}
	} else {
		for j := 0; j < len(argv); j++ {
			argTable.RawSetInt(int64(j), luavm.StringValue(argv[j]))
		}
	}
	s.Global().RawSetString("arg", luavm.TableValue(argTable))

	mainThread := s.MainThread()
	runChunk := func(source, name string, args []luavm.Value) bool {
		fn, lerr := s.Load(source, name, luavm.Nil)
		if lerr != nil {
			fmt.Fprintf(os.Stderr, "%s: %s\n", prog, lerr.Error())
			return false
		}
		_, err := mainThread.Call(fn, args...)
		if err != nil {
			fmt.Fprintf(os.Stderr, "%s: %s\n", prog, err.Error())
			if err.Value.Type() == luavm.TString {
				fmt.Fprintln(os.Stderr, mainThread.Traceback("", 0))
			}
			return false
		}
		return true
	}

	ok := true
	for _, ac := range actions {
		switch ac.kind {
		case actVersion:
			fmt.Println(versionString)
		case actEval:
			if !runChunk(ac.text, "=(command line)", nil) {
				ok = false
			}
		case actRequire:
			req := s.Global().RawGetString("require")
			_, err := mainThread.Call(req, luavm.StringValue(ac.text))
			if err != nil {
				fmt.Fprintf(os.Stderr, "%s: %s\n", prog, err.Error())
				ok = false
			}
		}
		if !ok {
			break
		}
	}
	if ok && scriptPos >= 0 {
		var scriptArgs []luavm.Value
		for _, a := range argv[scriptPos+1:] {
			scriptArgs = append(scriptArgs, luavm.StringValue(a))
		}
		var fn luavm.Value
		var lerr *luavm.LuaError
		if stdinScript {
			data, err := io.ReadAll(os.Stdin)
			if err != nil {
				fmt.Fprintf(os.Stderr, "%s: %v\n", prog, err)
				ok = false
			}
			if ok {
				fn, lerr = s.Load(string(data), "=stdin", luavm.Nil)
			}
		} else {
			fn, lerr = s.LoadFile(argv[scriptPos], "bt", luavm.Nil)
		}
		if ok {
			if lerr != nil {
				fmt.Fprintf(os.Stderr, "%s: %s\n", prog, lerr.Error())
				ok = false
			} else {
				_, err := mainThread.Call(fn, scriptArgs...)
				if err != nil {
					fmt.Fprintf(os.Stderr, "%s: %s\n", prog, err.Error())
					if err.Value.Type() == luavm.TString {
						fmt.Fprintln(os.Stderr, mainThread.Traceback("", 0))
					}
					ok = false
				}
			}
		}
	}
	if !ok {
		os.Exit(1)
	}
	if interactive || (scriptPos < 0 && len(actions) == 0) {
		repl(prog, s)
	}
}

func repl(prog string, s *luavm.State) {
	fmt.Println(versionString)
	fmt.Println("Type 'exit' or press Ctrl-D to leave.")
	scanner := bufio.NewScanner(os.Stdin)
	co := s.MainThread()
	for {
		fmt.Print("> ")
		if !scanner.Scan() {
			fmt.Println()
			return
		}
		line := scanner.Text()
		if strings.TrimSpace(line) == "" {
			continue
		}
		if strings.TrimSpace(line) == "exit" {
			return
		}
		fn, lerr := s.Load(line, "=stdin", luavm.Nil)
		if lerr != nil {
			// Try as an expression.
			fn, lerr = s.Load("return "+line, "=stdin", luavm.Nil)
		}
		if lerr != nil {
			fmt.Fprintln(os.Stderr, lerr.Error())
			continue
		}
		rets, err := co.Call(fn)
		if err != nil {
			fmt.Fprintln(os.Stderr, err.Error())
			continue
		}
		if len(rets) > 0 {
			parts := make([]string, len(rets))
			for i, v := range rets {
				ts := s.Global().RawGetString("tostring")
				vals, terr := co.Call(ts, v)
				if terr == nil && len(vals) > 0 {
					parts[i] = vals[0].Str()
				} else {
					parts[i] = v.String()
				}
			}
			fmt.Println(strings.Join(parts, "\t"))
		}
	}
}
