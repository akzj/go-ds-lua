package luavm

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"syscall"
)

const (
	luaFileBufSize   = 4096
	luaFileMaxNumLen = 1024
)

const (
	stdKindNone = 0
	stdKindIn   = 1
	stdKindOut  = 2
	stdKindErr  = 3
)

const (
	writeModeNone = 0
	writeModeFull = 1
	writeModeLine = 2
)

type luaPopen struct {
	cmd         *exec.Cmd
	mode        string
	readCloser  io.ReadCloser
	writeCloser io.WriteCloser
}

// luaFile is the Go representation stored inside a Lua file userdata.
type luaFile struct {
	file     *os.File
	reader   *bufio.Reader
	readSrc  io.Reader // non-nil for pipes
	writeSrc io.Writer // non-nil for pipes
	stdKind  int       // 0 = regular, 1/2/3 = stdin/stdout/stderr
	readable bool
	writable bool
	wmode    int
	wbuf     []byte
	closed   bool
	popen    *luaPopen
	full     bool
}

type fullDiskWriter struct{}

func (fullDiskWriter) Write([]byte) (int, error) { return 0, syscall.ENOSPC }

func errnoText(en syscall.Errno) string {
	s := en.Error()
	if s == "" {
		return "(no extra info)"
	}
	if s[0] >= 'a' && s[0] <= 'z' {
		return string(s[0]-'a'+'A') + s[1:]
	}
	return s
}

func luaFileIsDigit(c byte) bool { return c >= '0' && c <= '9' }

func luaFileIsHexDigit(c byte) bool {
	return (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
}

// fileErr builds the (nil, message, errno) result used by luaL_fileresult.
func (co *Thread) fileErr(fname string, err error) []Value {
	var en syscall.Errno
	code := int64(syscall.EIO)
	msg := "(no extra info)"
	if errors.As(err, &en) {
		code = int64(en)
		msg = errnoText(en)
	} else if err != nil {
		msg = err.Error()
	}
	if fname != "" {
		msg = fname + ": " + msg
	}
	return []Value{Nil, StringValue(msg), IntValue(code)}
}

func (co *Thread) errorText(err error) string {
	var en syscall.Errno
	if errors.As(err, &en) {
		return errnoText(en)
	}
	if err == nil {
		return "(no extra info)"
	}
	return err.Error()
}

// execResult implements luaL_execresult for a finished child process.
func (co *Thread) execResult(err error, ps *os.ProcessState) []Value {
	_ = ps
	if err == nil {
		return []Value{BoolValue(true), StringValue("exit"), IntValue(0)}
	}
	if ee, ok := err.(*exec.ExitError); ok {
		if ws, ok := ee.Sys().(syscall.WaitStatus); ok {
			if ws.Signaled() {
				return []Value{Nil, StringValue("signal"), IntValue(int64(ws.Signal()))}
			}
			return []Value{Nil, StringValue("exit"), IntValue(int64(ws.ExitStatus()))}
		}
		if code := ee.ExitCode(); code >= 0 {
			return []Value{Nil, StringValue("exit"), IntValue(int64(code))}
		}
		return []Value{Nil, StringValue("signal"), IntValue(0)}
	}
	return co.fileErr("", err)
}

// ---------------------------------------------------------------------------
// userdata helpers
// ---------------------------------------------------------------------------

func (s *State) fileMetaTable() *Table {
	mt, _ := s.libData["io.filemeta"].(*Table)
	return mt
}

func (s *State) newFileUserdata(lf *luaFile) Value {
	luaAllocEpoch.Add(1)
	noteAlloc()
	u := &UserData{data: lf, meta: s.fileMetaTable(), id: s.allocID()}
	v := UserDataValue(u)
	s.armFinalizer(v)
	return v
}

func (co *Thread) checkFileArg(args []Value, n int) *luaFile {
	v, ok := co.argAt(args, n)
	if !ok {
		co.badArgType(n, args, "FILE*")
	}
	if v.typ != TUserData {
		co.badArgType(n, args, "FILE*")
	}
	lf, ok := v.UserData().Data().(*luaFile)
	if !ok {
		co.badArgType(n, args, "FILE*")
	}
	return lf
}

func (co *Thread) toOpenStream(args []Value, n int) *luaFile {
	lf := co.checkFileArg(args, n)
	if lf.closed {
		co.runtimeError("attempt to use a closed file")
	}
	return lf
}

func (co *Thread) fileOfValue(v Value) *luaFile {
	if v.typ == TUserData {
		if lf, ok := v.UserData().Data().(*luaFile); ok {
			return lf
		}
	}
	co.runtimeError("attempt to use a closed file")
	return nil
}

func (co *Thread) ioDefault(key string) Value {
	return co.state.registry.RawGetString(key)
}

// ioDefaultOpen returns the default input/output file, checking that it is open.
func (co *Thread) ioDefaultOpen(key, what string) (*luaFile, Value) {
	v := co.ioDefault(key)
	if v.typ == TUserData {
		if lf, ok := v.UserData().Data().(*luaFile); ok {
			if lf.closed {
				co.runtimeError("default %s file is closed", what)
			}
			return lf, v
		}
	}
	co.runtimeError("default %s file is closed", what)
	return nil, Nil
}

// ---------------------------------------------------------------------------
// setup
// ---------------------------------------------------------------------------

func (s *State) openIO() {
	methods := NewTable()
	s.setTableFunc(methods, "read", fRead)
	s.setTableFunc(methods, "write", fWrite)
	s.setTableFunc(methods, "lines", fLines)
	s.setTableFunc(methods, "flush", fFlush)
	s.setTableFunc(methods, "seek", fSeek)
	s.setTableFunc(methods, "close", fClose)
	s.setTableFunc(methods, "setvbuf", fSetvbuf)

	meta := NewTable()
	meta.RawSetString("__name", StringValue("FILE*"))
	meta.RawSetString("__index", TableValue(methods))
	s.setTableFunc(meta, "__tostring", fileToString)
	s.setTableFunc(meta, "__gc", fileGC)
	s.setTableFunc(meta, "__close", fileGC)
	s.libData["io.filemeta"] = meta
	s.registry.RawSetString("FILE*", TableValue(meta))

	stdinVal := s.newFileUserdata(&luaFile{stdKind: stdKindIn, readable: true})
	stdoutVal := s.newFileUserdata(&luaFile{stdKind: stdKindOut, writable: true})
	stderrVal := s.newFileUserdata(&luaFile{stdKind: stdKindErr, writable: true})
	s.libData["io.stdin"] = stdinVal
	s.libData["io.stdout"] = stdoutVal
	s.libData["io.stderr"] = stderrVal
	s.registry.RawSetString("_IO_input", stdinVal)
	s.registry.RawSetString("_IO_output", stdoutVal)
	s.registry.RawSetString("_IO_stdin", stdinVal)
	s.registry.RawSetString("_IO_stdout", stdoutVal)
	s.registry.RawSetString("_IO_stderr", stderrVal)

	ioTable := NewTable()
	s.setTableFunc(ioTable, "open", ioOpen)
	s.setTableFunc(ioTable, "close", ioClose)
	s.setTableFunc(ioTable, "read", ioRead)
	s.setTableFunc(ioTable, "write", ioWrite)
	s.setTableFunc(ioTable, "lines", ioLines)
	s.setTableFunc(ioTable, "input", ioInput)
	s.setTableFunc(ioTable, "output", ioOutput)
	s.setTableFunc(ioTable, "popen", ioPopen)
	s.setTableFunc(ioTable, "tmpfile", ioTmpfile)
	s.setTableFunc(ioTable, "type", ioType)
	s.setTableFunc(ioTable, "flush", ioFlush)
	ioTable.RawSetString("stdin", stdinVal)
	ioTable.RawSetString("stdout", stdoutVal)
	ioTable.RawSetString("stderr", stderrVal)

	s.global.RawSetString("io", TableValue(ioTable))
	s.setLoaded("io", TableValue(ioTable))
}

// ---------------------------------------------------------------------------
// low level file operations
// ---------------------------------------------------------------------------

func (f *luaFile) readerSource(co *Thread) io.Reader {
	if f.readSrc != nil {
		return f.readSrc
	}
	switch f.stdKind {
	case stdKindIn:
		return co.state.stdin
	case stdKindOut, stdKindErr:
		return nil
	}
	return f.file
}

func (f *luaFile) writerDest(co *Thread) io.Writer {
	if f.full {
		return fullDiskWriter{}
	}
	if f.writeSrc != nil {
		return f.writeSrc
	}
	switch f.stdKind {
	case stdKindOut:
		return co.state.stdout
	case stdKindErr:
		return co.state.stderr
	case stdKindIn:
		return nil
	}
	return f.file
}

func (f *luaFile) osFileForSeek(co *Thread) *os.File {
	if f.file != nil {
		return f.file
	}
	var r interface{}
	switch f.stdKind {
	case stdKindIn:
		r = co.state.stdin
	case stdKindOut:
		r = co.state.stdout
	case stdKindErr:
		r = co.state.stderr
	default:
		return nil
	}
	if sf, ok := r.(*os.File); ok {
		return sf
	}
	return nil
}

func (f *luaFile) getReader(co *Thread) *bufio.Reader {
	if f.reader == nil {
		f.reader = bufio.NewReaderSize(f.readerSource(co), luaFileBufSize)
	}
	return f.reader
}

// discardRead moves the underlying file offset back over bytes that were read
// ahead into the buffered reader, so that writes and seeks start at the
// logical file position.
func (f *luaFile) discardRead(co *Thread) {
	if f.reader == nil {
		return
	}
	n := f.reader.Buffered()
	if n == 0 {
		return
	}
	src := f.readerSource(co)
	var sf *os.File
	if f.file != nil {
		sf = f.file
	} else if x, ok := src.(*os.File); ok {
		sf = x
	}
	if sf == nil {
		return
	}
	if _, err := sf.Seek(-int64(n), io.SeekCurrent); err != nil {
		return
	}
	f.reader.Reset(src)
}

func (f *luaFile) setBuffering(mode, size int) {
	if size <= 0 {
		size = 1024
	}
	f.wmode = mode
	if mode == writeModeNone {
		f.wbuf = nil
		return
	}
	f.wbuf = make([]byte, 0, size)
}

func (f *luaFile) flush(co *Thread) error {
	if len(f.wbuf) == 0 {
		return nil
	}
	return f.flushBuffered(co)
}

func (f *luaFile) flushBuffered(co *Thread) error {
	if len(f.wbuf) == 0 {
		return nil
	}
	dst := f.writerDest(co)
	if dst == nil {
		f.wbuf = f.wbuf[:0]
		return syscall.EBADF
	}
	for len(f.wbuf) > 0 {
		n, err := dst.Write(f.wbuf)
		if n > 0 && n <= len(f.wbuf) {
			copy(f.wbuf, f.wbuf[n:])
			f.wbuf = f.wbuf[:len(f.wbuf)-n]
		}
		if err != nil {
			// A failed flush discards the pending buffer, as C's stdio does
			// (so that a later fclose can still succeed).
			f.wbuf = f.wbuf[:0]
			return err
		}
		if n == 0 {
			f.wbuf = f.wbuf[:0]
			return io.ErrShortWrite
		}
	}
	return nil
}

func (f *luaFile) writeSome(co *Thread, p []byte) (int, error) {
	if !f.writable {
		return 0, syscall.EBADF
	}
	if f.wmode == writeModeNone || len(f.wbuf) == 0 && cap(f.wbuf) == 0 {
		dst := f.writerDest(co)
		if dst == nil {
			return 0, syscall.EBADF
		}
		return dst.Write(p)
	}
	total := 0
	for len(p) > 0 {
		if len(f.wbuf) >= cap(f.wbuf) {
			if err := f.flushBuffered(co); err != nil {
				return total, err
			}
		}
		space := cap(f.wbuf) - len(f.wbuf)
		if space <= 0 {
			return total, io.ErrShortWrite
		}
		k := len(p)
		if k > space {
			k = space
		}
		f.wbuf = append(f.wbuf, p[:k]...)
		total += k
		p = p[k:]
		if f.wmode == writeModeLine && bytes.IndexByte(f.wbuf, '\n') >= 0 {
			if err := f.flushBuffered(co); err != nil {
				return total, err
			}
		}
	}
	return total, nil
}

func (f *luaFile) readLine(co *Thread, chop bool) (string, bool, error) {
	r := f.getReader(co)
	data, err := r.ReadString('\n')
	if err != nil && err != io.EOF {
		return "", false, err
	}
	hasNL := len(data) > 0 && data[len(data)-1] == '\n'
	if chop && hasNL {
		data = data[:len(data)-1]
	}
	return data, hasNL || len(data) > 0, nil
}

func (f *luaFile) readAll(co *Thread) (string, bool, error) {
	r := f.getReader(co)
	data, err := io.ReadAll(r)
	if err != nil {
		return "", false, err
	}
	return string(data), true, nil
}

func (f *luaFile) readChars(co *Thread, n int64) (string, bool, error) {
	r := f.getReader(co)
	data, err := io.ReadAll(io.LimitReader(r, n))
	if err != nil {
		return "", false, err
	}
	return string(data), len(data) > 0, nil
}

func (f *luaFile) testEOF(co *Thread) (string, bool, error) {
	r := f.getReader(co)
	_, err := r.Peek(1)
	if err == io.EOF {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return "", true, nil
}

// readNumber implements the numeral prefix scan of read_number in liolib.c.
func (f *luaFile) readNumber(co *Thread) (Value, bool, error) {
	r := f.getReader(co)
	c := -1
	var rerr error
	get := func() {
		if rerr != nil {
			c = -1
			return
		}
		b, err := r.ReadByte()
		if err == io.EOF {
			c = -1
			return
		}
		if err != nil {
			rerr = err
			c = -1
			return
		}
		c = int(b)
	}
	var buf []byte
	overflow := false
	nextc := func() bool {
		if len(buf) >= luaFileMaxNumLen {
			buf = nil
			overflow = true
			return false
		}
		if c < 0 {
			return false
		}
		buf = append(buf, byte(c))
		get()
		return true
	}
	test2 := func(a, b byte) bool {
		if c == int(a) || c == int(b) {
			return nextc()
		}
		return false
	}
	readdigits := func(hex bool) int {
		count := 0
		for c >= 0 {
			ok := false
			if hex {
				ok = luaFileIsHexDigit(byte(c))
			} else {
				ok = luaFileIsDigit(byte(c))
			}
			if !ok || !nextc() {
				break
			}
			count++
		}
		return count
	}

	get()
	for c >= 0 && isSpace(byte(c)) {
		get()
	}
	count := 0
	hex := false
	test2('-', '+')
	if test2('0', '0') {
		if test2('x', 'X') {
			hex = true
		} else {
			count = 1
		}
	}
	count += readdigits(hex)
	if test2('.', '.') {
		count += readdigits(hex)
	}
	if count > 0 {
		if hex {
			if test2('p', 'P') {
				test2('-', '+')
				readdigits(false)
			}
		} else if test2('e', 'E') {
			test2('-', '+')
			readdigits(false)
		}
	}
	if c >= 0 {
		_ = r.UnreadByte()
	}
	if rerr != nil {
		return Nil, false, rerr
	}
	if overflow || len(buf) == 0 {
		return Nil, false, nil
	}
	v, ok := ParseLuaNumber(string(buf))
	if !ok {
		return Nil, false, nil
	}
	return v, true, nil
}

// gRead implements g_read from liolib.c. args is the argument slice as seen by
// the Lua function and first is the (1-based) index of the first format.
func (co *Thread) gRead(args []Value, lf *luaFile, first int) []Value {
	if !lf.readable {
		return co.fileErr("", syscall.EBADF)
	}
	if err := lf.flush(co); err != nil {
		return co.fileErr("", err)
	}
	nargs := len(args) - (first - 1)
	if nargs <= 0 {
		s, ok, err := lf.readLine(co, true)
		if err != nil {
			return co.fileErr("", err)
		}
		if ok {
			return []Value{StringValue(s)}
		}
		return []Value{Nil}
	}
	results := make([]Value, 0, nargs)
	success := true
	for i := first - 1; i < len(args) && success; i++ {
		v := args[i]
		if v.IsNumber() {
			l := co.checkIntegerArg(args, i+1)
			if l < 0 {
				co.runtimeError("not enough memory")
			}
			var s string
			var ok bool
			var err error
			if l == 0 {
				s, ok, err = lf.testEOF(co)
			} else {
				s, ok, err = lf.readChars(co, l)
			}
			if err != nil {
				return co.fileErr("", err)
			}
			if ok {
				results = append(results, StringValue(s))
			} else {
				results = append(results, Nil)
			}
			success = ok
			continue
		}
		opt := co.checkStringArg(args, i+1)
		if strings.HasPrefix(opt, "*") {
			opt = opt[1:]
		}
		if len(opt) == 0 {
			co.argError(i+1, "invalid format")
		}
		switch opt[0] {
		case 'n':
			nv, ok, err := lf.readNumber(co)
			if err != nil {
				return co.fileErr("", err)
			}
			if ok {
				results = append(results, nv)
			} else {
				results = append(results, Nil)
			}
			success = ok
		case 'l', 'L':
			s, ok, err := lf.readLine(co, opt[0] == 'l')
			if err != nil {
				return co.fileErr("", err)
			}
			if ok {
				results = append(results, StringValue(s))
			} else {
				results = append(results, Nil)
			}
			success = ok
		case 'a':
			s, _, err := lf.readAll(co)
			if err != nil {
				return co.fileErr("", err)
			}
			results = append(results, StringValue(s))
			success = true
		default:
			co.argError(i+1, "invalid format")
		}
	}
	return results
}

// gWrite implements g_write from liolib.c. ret is the value to return on
// success (the file handle).
func (co *Thread) gWrite(args []Value, lf *luaFile, first int, ret Value) []Value {
	lf.discardRead(co)
	total := int64(0)
	for i := first - 1; i < len(args); i++ {
		v := args[i]
		var s string
		switch {
		case v.typ == TString:
			s = v.str
		case v.IsNumber():
			s = NumberToString(v)
		default:
			co.badArgType(i+1, args, "string")
		}
		n, err := lf.writeSome(co, []byte(s))
		total += int64(n)
		if err != nil || n < len(s) {
			if err == nil {
				err = syscall.EIO
			}
			res := co.fileErr("", err)
			return append(res, IntValue(total))
		}
	}
	return []Value{ret}
}

func (f *luaFile) closeInternal(co *Thread) []Value {
	if f.closed {
		return []Value{BoolValue(true)}
	}
	if f.stdKind != stdKindNone {
		return []Value{Nil, StringValue("cannot close standard file")}
	}
	if f.popen != nil {
		p := f.popen
		var flushErr error
		if p.mode == "w" {
			flushErr = f.flush(co)
		}
		if p.writeCloser != nil {
			p.writeCloser.Close()
		}
		if p.readCloser != nil {
			p.readCloser.Close()
		}
		waitErr := p.cmd.Wait()
		f.closed = true
		f.reader = nil
		if flushErr != nil {
			return co.fileErr("", flushErr)
		}
		return co.execResult(waitErr, p.cmd.ProcessState)
	}
	var flushErr error
	if f.writable {
		flushErr = f.flush(co)
	}
	f.reader = nil
	var closeErr error
	if f.file != nil {
		closeErr = f.file.Close()
	}
	f.closed = true
	if flushErr != nil {
		return co.fileErr("", flushErr)
	}
	if closeErr != nil {
		return co.fileErr("", closeErr)
	}
	return []Value{BoolValue(true)}
}

// ---------------------------------------------------------------------------
// file methods
// ---------------------------------------------------------------------------

func fRead(co *Thread, args []Value) []Value {
	lf := co.toOpenStream(args, 1)
	return co.gRead(args, lf, 2)
}

func fWrite(co *Thread, args []Value) []Value {
	lf := co.toOpenStream(args, 1)
	return co.gWrite(args, lf, 2, args[0])
}

func fFlush(co *Thread, args []Value) []Value {
	lf := co.toOpenStream(args, 1)
	if err := lf.flush(co); err != nil {
		return co.fileErr("", err)
	}
	return []Value{BoolValue(true)}
}

func fClose(co *Thread, args []Value) []Value {
	lf := co.toOpenStream(args, 1)
	return lf.closeInternal(co)
}

func fSeek(co *Thread, args []Value) []Value {
	lf := co.toOpenStream(args, 1)
	op := co.checkOption(args, 2, "cur", "set", "cur", "end")
	offset := co.optIntegerArg(args, 3, 0)
	if err := lf.flush(co); err != nil {
		return co.fileErr("", err)
	}
	lf.discardRead(co)
	sf := lf.osFileForSeek(co)
	if sf == nil {
		return co.fileErr("", syscall.ESPIPE)
	}
	whence := io.SeekCurrent
	switch op {
	case "set":
		whence = io.SeekStart
	case "end":
		whence = io.SeekEnd
	}
	pos, err := sf.Seek(offset, whence)
	if err != nil {
		return co.fileErr("", err)
	}
	return []Value{IntValue(pos)}
}

func fSetvbuf(co *Thread, args []Value) []Value {
	lf := co.toOpenStream(args, 1)
	if _, ok := co.argAt(args, 2); !ok {
		co.badArgType(2, args, "string")
	}
	mode := co.checkStringArg(args, 2)
	m := writeModeNone
	switch mode {
	case "no":
		m = writeModeNone
	case "full":
		m = writeModeFull
	case "line":
		m = writeModeLine
	default:
		co.argError(2, fmt.Sprintf("invalid option '%s'", mode))
	}
	size := co.optIntegerArg(args, 3, 1024)
	if err := lf.flush(co); err != nil {
		return co.fileErr("", err)
	}
	lf.setBuffering(m, int(size))
	return []Value{BoolValue(true)}
}

// ---------------------------------------------------------------------------
// line iterators
// ---------------------------------------------------------------------------

func (co *Thread) newLinesIterator(lf *luaFile, formats []Value, toclose bool) Value {
	fmts := append([]Value(nil), formats...)
	fn := func(co *Thread, _ []Value) []Value {
		if lf.closed {
			co.runtimeError("attempt to use a closed file")
		}
		results := co.gRead(fmts, lf, 1)
		if len(results) == 0 {
			return nil
		}
		if results[0].Truthy() {
			return results
		}
		if len(results) > 1 {
			msg := results[1].String()
			if results[1].typ == TString {
				msg = results[1].str
			}
			co.runtimeError("%s", msg)
		}
		if toclose {
			res := lf.closeInternal(co)
			if len(res) > 1 {
				msg := "close failed"
				if res[1].typ == TString {
					msg = res[1].str
				}
				co.runtimeError("%s", msg)
			}
		}
		return nil
	}
	return NativeValue(co.state.newNative("lines iterator", fn))
}

func fLines(co *Thread, args []Value) []Value {
	lf := co.toOpenStream(args, 1)
	formats := args[1:]
	if len(formats) > 250 {
		co.argError(252, "too many arguments")
	}
	return []Value{co.newLinesIterator(lf, formats, false)}
}

func ioLines(co *Thread, args []Value) []Value {
	var fileVal Value
	var lf *luaFile
	toclose := false
	if len(args) == 0 || args[0].IsNil() {
		fileVal = co.ioDefault("_IO_input")
		lf = co.fileOfValue(fileVal)
		if lf.closed {
			co.runtimeError("attempt to use a closed file")
		}
	} else {
		filename := co.checkStringArg(args, 1)
		f, err := newLuaFileFromOS(filename, "r")
		if err != nil {
			co.runtimeError("cannot open file '%s' (%s)", filename, co.errorText(err))
		}
		lf = f
		fileVal = co.state.newFileUserdata(lf)
		toclose = true
	}
	var formats []Value
	if len(args) > 1 {
		formats = args[1:]
	}
	if len(formats) > 250 {
		co.argError(252, "too many arguments")
	}
	iter := co.newLinesIterator(lf, formats, toclose)
	if toclose {
		return []Value{iter, Nil, Nil, fileVal}
	}
	return []Value{iter}
}

// ---------------------------------------------------------------------------
// io library functions
// ---------------------------------------------------------------------------

func validLuaFileMode(mode string) bool {
	_, _, _, ok := parseLuaFileMode(mode)
	return ok
}

func parseLuaFileMode(mode string) (flags int, readable, writable, ok bool) {
	if len(mode) == 0 {
		return 0, false, false, false
	}
	switch mode[0] {
	case 'r':
		flags = os.O_RDONLY
		readable = true
	case 'w':
		flags = os.O_WRONLY | os.O_CREATE | os.O_TRUNC
		writable = true
	case 'a':
		flags = os.O_WRONLY | os.O_CREATE | os.O_APPEND
		writable = true
	default:
		return 0, false, false, false
	}
	i := 1
	if i < len(mode) && mode[i] == '+' {
		flags &^= os.O_RDONLY | os.O_WRONLY
		flags |= os.O_RDWR
		readable = true
		writable = true
		i++
	}
	for ; i < len(mode); i++ {
		if mode[i] != 'b' {
			return 0, false, false, false
		}
	}
	return flags, readable, writable, true
}

func newLuaFileFromOS(filename, mode string) (*luaFile, error) {
	flags, readable, writable, ok := parseLuaFileMode(mode)
	if !ok {
		return nil, syscall.EINVAL
	}
	f, err := os.OpenFile(filename, flags, 0666)
	if err != nil {
		if filename == "/dev/full" && writable {
			// Some portable platforms (notably macOS) have no /dev/full;
			// provide its observable write-flush failure semantics.
			lf := &luaFile{writable: true, wmode: writeModeFull,
				wbuf: make([]byte, 0, luaFileBufSize), full: true}
			return lf, nil
		}
		return nil, err
	}
	lf := &luaFile{file: f, readable: readable, writable: writable}
	if writable {
		lf.wmode = writeModeFull
		lf.wbuf = make([]byte, 0, luaFileBufSize)
	}
	return lf, nil
}

func ioOpen(co *Thread, args []Value) []Value {
	filename := co.checkStringArg(args, 1)
	mode := co.optStringArg(args, 2, "r")
	if !validLuaFileMode(mode) {
		co.argError(2, "invalid mode")
	}
	lf, err := newLuaFileFromOS(filename, mode)
	if err != nil {
		return co.fileErr(filename, err)
	}
	return []Value{co.state.newFileUserdata(lf)}
}

func ioClose(co *Thread, args []Value) []Value {
	if len(args) == 0 {
		v := co.ioDefault("_IO_output")
		lf := co.fileOfValue(v)
		if lf.closed {
			co.runtimeError("attempt to use a closed file")
		}
		return lf.closeInternal(co)
	}
	return fClose(co, args)
}

func ioRead(co *Thread, args []Value) []Value {
	lf, _ := co.ioDefaultOpen("_IO_input", "input")
	return co.gRead(args, lf, 1)
}

func ioWrite(co *Thread, args []Value) []Value {
	lf, val := co.ioDefaultOpen("_IO_output", "output")
	res := co.gWrite(args, lf, 1, val)
	if len(res) == 1 {
		// The reference implementation relies on lua_close/GC to flush the
		// default output at program exit. This VM has no finalizers, so make
		// sure data written through io.write reaches the file before exit.
		_ = lf.flush(co)
	}
	return res
}

func ioFlush(co *Thread, args []Value) []Value {
	lf, _ := co.ioDefaultOpen("_IO_output", "output")
	if err := lf.flush(co); err != nil {
		return co.fileErr("", err)
	}
	return []Value{BoolValue(true)}
}

func ioType(co *Thread, args []Value) []Value {
	v := co.checkAny(args, 1)
	if v.typ == TUserData {
		if lf, ok := v.UserData().Data().(*luaFile); ok {
			if lf.closed {
				return []Value{StringValue("closed file")}
			}
			return []Value{StringValue("file")}
		}
	}
	return []Value{Nil}
}

func ioInput(co *Thread, args []Value) []Value {
	return co.gIoFile(args, "_IO_input", "r")
}

func ioOutput(co *Thread, args []Value) []Value {
	return co.gIoFile(args, "_IO_output", "w")
}

func (co *Thread) gIoFile(args []Value, key, mode string) []Value {
	if len(args) == 0 || args[0].IsNil() {
		return []Value{co.ioDefault(key)}
	}
	v := args[0]
	var newVal Value
	switch v.typ {
	case TString, TInt, TFloat:
		filename := co.checkStringArg(args, 1)
		lf, err := newLuaFileFromOS(filename, mode)
		if err != nil {
			co.runtimeError("cannot open file '%s' (%s)", filename, co.errorText(err))
		}
		newVal = co.state.newFileUserdata(lf)
	default:
		lf := co.checkFileArg(args, 1)
		if lf.closed {
			co.runtimeError("attempt to use a closed file")
		}
		newVal = v
	}
	co.state.registry.RawSetString(key, newVal)
	return []Value{newVal}
}

func ioTmpfile(co *Thread, args []Value) []Value {
	f, err := os.CreateTemp("", "lua_*")
	if err != nil {
		return co.fileErr("", err)
	}
	_ = os.Remove(f.Name())
	lf := &luaFile{file: f, readable: true, writable: true, wmode: writeModeFull,
		wbuf: make([]byte, 0, luaFileBufSize)}
	return []Value{co.state.newFileUserdata(lf)}
}

func ioPopen(co *Thread, args []Value) []Value {
	cmdstr := co.checkStringArg(args, 1)
	mode := co.optStringArg(args, 2, "r")
	if mode != "r" && mode != "w" {
		co.argError(2, "invalid mode")
	}
	cmd := exec.Command("sh", "-c", cmdstr)
	cmd.Stderr = os.Stderr
	p := &luaPopen{cmd: cmd, mode: mode}
	var lf *luaFile
	if mode == "r" {
		cmd.Stdin = os.Stdin
		pipe, err := cmd.StdoutPipe()
		if err != nil {
			return co.fileErr(cmdstr, err)
		}
		p.readCloser = pipe
		if err := cmd.Start(); err != nil {
			return co.fileErr(cmdstr, err)
		}
		lf = &luaFile{popen: p, readable: true, readSrc: pipe}
	} else {
		cmd.Stdout = os.Stdout
		pipe, err := cmd.StdinPipe()
		if err != nil {
			return co.fileErr(cmdstr, err)
		}
		p.writeCloser = pipe
		if err := cmd.Start(); err != nil {
			return co.fileErr(cmdstr, err)
		}
		lf = &luaFile{popen: p, writable: true, writeSrc: pipe,
			wmode: writeModeFull, wbuf: make([]byte, 0, luaFileBufSize)}
	}
	return []Value{co.state.newFileUserdata(lf)}
}

// ---------------------------------------------------------------------------
// metamethods
// ---------------------------------------------------------------------------

func fileToString(co *Thread, args []Value) []Value {
	lf := co.checkFileArg(args, 1)
	if lf.closed {
		return []Value{StringValue("file (closed)")}
	}
	return []Value{StringValue(fmt.Sprintf("file (%p)", lf))}
}

func fileGC(co *Thread, args []Value) []Value {
	lf := co.checkFileArg(args, 1)
	if lf.stdKind != stdKindNone || lf.closed {
		return nil
	}
	_ = lf.closeInternal(co)
	return nil
}
