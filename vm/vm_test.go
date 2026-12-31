package luavm

import (
	"bytes"
	"io"
	"strings"
	"testing"
)

func runLuaTest(t *testing.T, s *State, script string) {
	t.Helper()
	fn, lerr := s.Load(script, "=test", Nil)
	if lerr != nil {
		t.Fatalf("load failed: %v", lerr)
	}
	if _, err := s.MainThread().Call(fn); err != nil {
		t.Fatalf("execution failed: %v\n%s", err, s.MainThread().Traceback("", 0))
	}
}

func TestWeakTableCollection(t *testing.T) {
	s := NewState()
	s.SetStdout(io.Discard)
	script := `
local function makeWeakValue()
  local w = setmetatable({}, {__mode = "v"})
  w[1] = {}
  return w
end
local w = makeWeakValue()
local n = 0
while w[1] ~= nil do
  local junk = {}
  n = n + 1
  if n > 200000 then error("weak value was not cleared") end
end

local function makeWeakKey()
  local wk = setmetatable({}, {__mode = "k"})
  local k = {}
  wk[k] = true
  return wk
end
local wk = makeWeakKey()
n = 0
while next(wk) ~= nil do
  local junk = {}
  n = n + 1
  if n > 200000 then error("weak key was not cleared") end
end

local function makeEphemeron()
  local e = setmetatable({}, {__mode = "k"})
  local a, b = {}, {}
  e[a] = b
  b.back = a
  return e
end
local e = makeEphemeron()
n = 0
while next(e) ~= nil do
  local junk = {}
  n = n + 1
  if n > 200000 then error("ephemeron cycle was not cleared") end
end

local keep = {}
local live = setmetatable({}, {__mode = "k"})
live[keep] = "kept"
collectgarbage()
assert(live[keep] == "kept")
`
	runLuaTest(t, s, script)
}

func TestCollectGarbageStepAndStop(t *testing.T) {
	s := NewState()
	s.SetStdout(io.Discard)
	script := `
local function dosteps(siz)
  collectgarbage()
  local a = {}
  for i = 1, 100 do a[i] = {{}}; local b = {} end
  local i = 0
  repeat
    i = i + 1
    if i > 100000 then error("collectgarbage step made no progress") end
  until collectgarbage("step", siz)
  return i
end

collectgarbage("stop")
assert(collectgarbage("isrunning") == false)
local s10 = dosteps(10)
local s2 = dosteps(2)
assert(s10 < s2, string.format("expected fewer steps for larger size: %d vs %d", s10, s2))
collectgarbage("step")
assert(collectgarbage("isrunning") == false)
collectgarbage("restart")
assert(collectgarbage("isrunning") == true)
assert(collectgarbage("step", 1000) == true)
`
	runLuaTest(t, s, script)
}

func TestUnpackStackLimit(t *testing.T) {
	s := NewState()
	s.SetStdout(io.Discard)
	script := `
local function try(n)
  local co = coroutine.create(function() return table.unpack({}, 1, n) end)
  local ok = coroutine.resume(co)
  return ok
end
assert(try(10))
assert(try(999999))
assert(not try(1000000))
assert(not try(1000001))
`
	runLuaTest(t, s, script)
}

func TestStateIgnoreEnv(t *testing.T) {
	t.Setenv("LUA_PATH_5_5", "")
	t.Setenv("LUA_PATH", "/custom/?.lua")
	t.Setenv("LUA_CPATH", "/custom/?.so")

	normal := NewState()
	pkg := normal.Global().RawGetString("package").Table()
	if got := pkg.RawGetString("path").Str(); got != "/custom/?.lua" {
		t.Fatalf("expected env LUA_PATH, got %q", got)
	}
	if got := pkg.RawGetString("cpath").Str(); got != "/custom/?.so" {
		t.Fatalf("expected env LUA_CPATH, got %q", got)
	}

	ignored := NewStateWithOptions(Options{IgnoreEnv: true})
	pkg = ignored.Global().RawGetString("package").Table()
	if got := pkg.RawGetString("path").Str(); got != defaultLuaPath {
		t.Fatalf("expected default LUA_PATH, got %q", got)
	}
	if got := pkg.RawGetString("cpath").Str(); got != "" {
		t.Fatalf("expected empty default LUA_CPATH, got %q", got)
	}
}

func TestWarnings(t *testing.T) {
	s := NewState()
	var out bytes.Buffer
	s.SetStderr(&out)
	s.SetStdout(io.Discard)

	runLuaTest(t, s, `warn("hidden")`)
	if out.Len() != 0 {
		t.Fatalf("warning printed while disabled: %q", out.String())
	}

	s.SetWarnings(true)
	runLuaTest(t, s, `warn("shown")`)
	runLuaTest(t, s, `warn("@off"); warn("again")`)
	runLuaTest(t, s, `warn("@on"); warn("up", "down")`)
	want := "Lua warning: shown\nLua warning: updown\n"
	if got := out.String(); got != want {
		t.Fatalf("unexpected warnings output: got %q want %q", got, want)
	}
	if !strings.Contains(want, "updown") {
		t.Fatal("unreachable")
	}
}
