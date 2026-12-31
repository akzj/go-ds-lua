package luavm

import (
	"fmt"
	"os"
	"strings"
)

const defaultLuaPath = "./?.lua;./?/init.lua;/usr/local/share/lua/5.5/?.lua;/usr/local/share/lua/5.5/?/init.lua;/usr/local/lib/lua/5.5/?.lua;/usr/local/lib/lua/5.5/?/init.lua"

func (s *State) expandPathEnv(envName, def string) string {
	if s.ignoreEnv {
		return def
	}
	p := os.Getenv(envName + "_5_5")
	if p == "" {
		p = os.Getenv(envName)
	}
	if p == "" {
		return def
	}
	if strings.Contains(p, ";;") {
		p = strings.ReplaceAll(p, ";;", ";"+def+";")
	}
	return p
}

func searchPath(name, path, sep, rep string) (string, string) {
	if sep != "" {
		name = strings.ReplaceAll(name, sep, rep)
	}
	var tried strings.Builder
	for _, tmpl := range strings.Split(path, ";") {
		if tmpl == "" {
			tmpl = "?"
		}
		fname := strings.ReplaceAll(tmpl, "?", name)
		if st, err := os.Stat(fname); err == nil && !st.IsDir() {
			if f, err := os.Open(fname); err == nil {
				f.Close()
				return fname, ""
			}
		}
		if tried.Len() == 0 {
			tried.WriteString("no file '" + fname + "'")
		} else {
			tried.WriteString("\n\tno file '" + fname + "'")
		}
	}
	return "", tried.String()
}

func (s *State) openPackage() {
	pkg := NewTable()
	pkg.RawSetString("path", StringValue(s.expandPathEnv("LUA_PATH", defaultLuaPath)))
	pkg.RawSetString("cpath", StringValue(s.expandPathEnv("LUA_CPATH", "")))
	pkg.RawSetString("config", StringValue("/\n;\n?\n!\n-\n"))
	pkg.RawSetString("loaded", TableValue(s.loaded))
	preload := s.registry.RawGetString("_PRELOAD").Table()
	pkg.RawSetString("preload", TableValue(preload))
	s.setTableFunc(pkg, "searchpath", func(co *Thread, args []Value) []Value {
		name := co.checkStringArg(args, 1)
		path := co.checkStringArg(args, 2)
		sep := co.optStringArg(args, 3, ".")
		rep := co.optStringArg(args, 4, "/")
		found, msg := searchPath(name, path, sep, rep)
		if found != "" {
			return []Value{StringValue(found)}
		}
		return []Value{Nil, StringValue(msg)}
	})
	s.setTableFunc(pkg, "loadlib", func(co *Thread, args []Value) []Value {
		co.checkStringArg(args, 1)
		co.checkStringArg(args, 2)
		return []Value{Nil, StringValue("dynamic libraries are not enabled"), StringValue("init")}
	})
	searchers := NewTable()
	// Searcher 1: package.preload.
	searchers.RawSetInt(1, NativeValue(s.newNative("preload searcher", func(co *Thread, args []Value) []Value {
		name := co.checkStringArg(args, 1)
		loader := preload.RawGetString(name)
		if !loader.IsNil() {
			return []Value{loader, StringValue(":preload:")}
		}
		return []Value{StringValue("\n\tno field package.preload['" + name + "']")}
	})))
	// Searcher 2: Lua source files.
	searchers.RawSetInt(2, NativeValue(s.newNative("Lua searcher", func(co *Thread, args []Value) []Value {
		name := co.checkStringArg(args, 1)
		pathV := pkg.RawGetString("path")
		if pathV.typ != TString {
			co.runtimeError("'package.path' must be a string")
		}
		path := pathV.str
		filename, msg := searchPath(name, path, ".", "/")
		if filename == "" {
			return []Value{StringValue("\n\t" + msg)}
		}
		fn, lerr := co.state.loadFileChunk(filename, "bt", Nil, false)
		if lerr != nil {
			panic(&LuaError{Value: StringValue(fmt.Sprintf("error loading module '%s' from file '%s':\n\t%s", name, filename, lerr.Error()))})
		}
		return []Value{fn, StringValue(filename)}
	})))
	// Searcher 3: C libraries. They are unavailable in this pure-Go VM, but
	// keep the searcher in place so that package.searchers has the standard
	// layout and error aggregation.
	searchers.RawSetInt(3, NativeValue(s.newNative("C searcher", func(co *Thread, args []Value) []Value {
		name := co.checkStringArg(args, 1)
		cpathV := pkg.RawGetString("cpath")
		if cpathV.typ != TString {
			co.runtimeError("'package.cpath' must be a string")
		}
		cpath := cpathV.str
		_, msg := searchPath(name, cpath, ".", "/")
		return []Value{StringValue("\n\t" + msg)}
	})))
	// Searcher 4: C root libraries.
	searchers.RawSetInt(4, NativeValue(s.newNative("C root searcher", func(co *Thread, args []Value) []Value {
		name := co.checkStringArg(args, 1)
		if i := strings.IndexByte(name, '.'); i >= 0 {
			name = name[:i]
		} else {
			return []Value{Nil}
		}
		return []Value{Nil, StringValue("\n\tno module '" + name + "' in file 'x'")}
	})))
	pkg.RawSetString("searchers", TableValue(searchers))
	s.setGlobalFunc("require", func(co *Thread, args []Value) []Value {
		name := co.checkStringArg(args, 1)
		loaded := s.loaded.RawGetString(name)
		if loaded.Truthy() {
			return []Value{loaded}
		}
		searchersV := pkg.RawGetString("searchers")
		if searchersV.typ != TTable {
			co.runtimeError("'package.searchers' must be a table")
		}
		st := searchersV.Table()
		var messages strings.Builder
		for i := int64(1); ; i++ {
			searcher := st.RawGetInt(i)
			if searcher.IsNil() {
				break
			}
			if searcher.typ != TFunction {
				co.runtimeError("'package.searchers' must be a table")
			}
			res := co.call(searcher, []Value{StringValue(name)})
			loader := Nil
			extra := Nil
			if len(res) > 0 {
				loader = res[0]
			}
			if len(res) > 1 {
				extra = res[1]
			}
			if loader.typ == TString {
				messages.WriteString(loader.str)
				continue
			}
			if loader.typ != TFunction {
				if !loader.IsNil() {
					co.runtimeError("'package.searchers' must return a function or a string")
				}
				continue
			}
			out := co.call(loader, []Value{StringValue(name), extra})
			result := Nil
			if len(out) > 0 {
				result = out[0]
			}
			if !result.IsNil() {
				s.loaded.RawSetString(name, result)
			}
			mod := s.loaded.RawGetString(name)
			if mod.IsNil() {
				mod = BoolValue(true)
				s.loaded.RawSetString(name, mod)
			}
			return []Value{mod, extra}
		}
		panic(&LuaError{Value: StringValue(fmt.Sprintf("module '%s' not found:%s", name, messages.String()))})
	})
	s.global.RawSetString("package", TableValue(pkg))
	s.setLoaded("package", TableValue(pkg))
}

var _ = fmt.Sprintf
