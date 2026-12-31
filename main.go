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
	actWarn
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
		switch {
		case strings.HasPrefix(a, "-e"):
			chunk := a[2:]
			if chunk == "" {
				i++
				if i >= len(argv) || strings.HasPrefix(argv[i], "-") {
					usage(prog)
					os.Exit(1)
				}
				chunk = argv[i]
			}
			actions = append(actions, action{kind: actEval, text: chunk})
			i++
		case strings.HasPrefix(a, "-l"):
			name := a[2:]
			if name == "" {
				i++
				if i >= len(argv) || strings.HasPrefix(argv[i], "-") {
					usage(prog)
					os.Exit(1)
				}
				name = argv[i]
			}
			actions = append(actions, action{kind: actRequire, text: name})
			i++
		case a == "-v":
			actions = append(actions, action{kind: actVersion})
			i++
		case a == "-i":
			interactive = true
			i++
		case a == "-W":
			actions = append(actions, action{kind: actWarn})
			i++
		case a == "-E":
			noEnv = true
			i++
		default:
			usage(prog)
			os.Exit(1)
		}
	}

	s := luavm.NewStateWithOptions(luavm.Options{IgnoreEnv: noEnv})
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
	runLoaded := func(fn luavm.Value, lerr *luavm.LuaError, args []luavm.Value) bool {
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
	runChunk := func(source, name string, args []luavm.Value) bool {
		fn, lerr := s.Load(source, name, luavm.Nil)
		return runLoaded(fn, lerr, args)
	}

	ok := true
	if !noEnv {
		initName := "LUA_INIT_5_5"
		init, found := os.LookupEnv(initName)
		if !found {
			initName = "LUA_INIT"
			init, found = os.LookupEnv(initName)
		}
		if found {
			if strings.HasPrefix(init, "@") {
				fn, lerr := s.LoadFile(init[1:], "bt", luavm.Nil)
				ok = runLoaded(fn, lerr, nil)
			} else {
				ok = runChunk(init, "="+initName, nil)
			}
		}
	}
	if ok {
		for _, ac := range actions {
			switch ac.kind {
			case actVersion:
				fmt.Println(versionString)
			case actWarn:
				s.SetWarnings(true)
			case actEval:
				if !runChunk(ac.text, "=(command line)", nil) {
					ok = false
				}
			case actRequire:
				modName := ac.text
				globalName := ac.text
				if idx := strings.IndexByte(ac.text, '='); idx >= 0 {
					globalName = ac.text[:idx]
					modName = ac.text[idx+1:]
				} else if idx := strings.IndexByte(ac.text, '-'); idx >= 0 {
					globalName = ac.text[:idx]
				}
				req := s.Global().RawGetString("require")
				res, err := mainThread.Call(req, luavm.StringValue(modName))
				if err != nil {
					fmt.Fprintf(os.Stderr, "%s: %s\n", prog, err.Error())
					ok = false
				} else {
					mod := luavm.Nil
					if len(res) > 0 {
						mod = res[0]
					}
					s.Global().RawSetString(globalName, mod)
				}
			}
			if !ok {
				break
			}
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
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	co := s.MainThread()
	run := func(fn luavm.Value, lerr *luavm.LuaError) {
		if lerr != nil {
			fmt.Fprintln(os.Stderr, lerr.Error())
			return
		}
		rets, err := co.Call(fn)
		if err != nil {
			fmt.Fprintln(os.Stderr, err.Error())
			return
		}
		if len(rets) == 0 {
			return
		}
		ts := s.Global().RawGetString("tostring")
		parts := make([]string, len(rets))
		for i, v := range rets {
			vals, terr := co.Call(ts, v)
			if terr == nil && len(vals) > 0 {
				parts[i] = vals[0].Str()
			} else {
				parts[i] = v.String()
			}
		}
		fmt.Println(strings.Join(parts, "\t"))
	}
	var pending strings.Builder
	for {
		if pending.Len() == 0 {
			fmt.Print("> ")
		} else {
			fmt.Print(">> ")
		}
		if !scanner.Scan() {
			fmt.Println()
			return
		}
		line := scanner.Text()
		if pending.Len() == 0 {
			trimmed := strings.TrimSpace(line)
			if trimmed == "" {
				continue
			}
			if trimmed == "exit" {
				return
			}
			if strings.HasPrefix(trimmed, "=") {
				fn, lerr := s.Load("return "+trimmed[1:], "=stdin", luavm.Nil)
				run(fn, lerr)
				continue
			}
			// Try as an expression first, matching the standalone Lua REPL.
			if fn, lerr := s.Load("return "+line+";", "=stdin", luavm.Nil); lerr == nil {
				run(fn, nil)
				continue
			}
		}
		if pending.Len() > 0 {
			pending.WriteByte('\n')
		}
		pending.WriteString(line)
		source := pending.String()
		fn, lerr := s.Load(source, "=stdin", luavm.Nil)
		if lerr != nil && isIncompleteChunk(lerr.Error()) {
			continue
		}
		pending.Reset()
		run(fn, lerr)
	}
}

func isIncompleteChunk(msg string) bool {
	msg = strings.TrimSpace(msg)
	return strings.HasSuffix(msg, "<eof>") || strings.HasSuffix(msg, "'<eof>'")
}
