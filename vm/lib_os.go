package luavm

import (
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

const (
	osMinInt32 = -1 << 31
	osMaxInt32 = 1<<31 - 1
)

func osYearFits(y int) bool {
	v := int64(y) - 1900
	return v >= osMinInt32 && v <= osMaxInt32
}

// osIsDST reports whether t is in daylight saving time, by comparing its UTC
// offset with the smaller of the offsets at the start of January and July of
// the same year.
func osIsDST(t time.Time) bool {
	_, off := t.Zone()
	y := t.Year()
	jan := time.Date(y, 1, 1, 0, 0, 0, 0, t.Location())
	jul := time.Date(y, 7, 1, 0, 0, 0, 0, t.Location())
	_, oj := jan.Zone()
	_, ol := jul.Zone()
	min := oj
	if ol < min {
		min = ol
	}
	return off > min
}

func osSameLocalFields(a, b time.Time) bool {
	return a.Year() == b.Year() && a.Month() == b.Month() && a.Day() == b.Day() &&
		a.Hour() == b.Hour() && a.Minute() == b.Minute() && a.Second() == b.Second()
}

func setLuaDateFields(tbl *Table, t time.Time) {
	tbl.RawSetString("year", IntValue(int64(t.Year())))
	tbl.RawSetString("month", IntValue(int64(int(t.Month()))))
	tbl.RawSetString("day", IntValue(int64(t.Day())))
	tbl.RawSetString("hour", IntValue(int64(t.Hour())))
	tbl.RawSetString("min", IntValue(int64(t.Minute())))
	tbl.RawSetString("sec", IntValue(int64(t.Second())))
	tbl.RawSetString("wday", IntValue(int64(int(t.Weekday())+1)))
	tbl.RawSetString("yday", IntValue(int64(t.YearDay())))
	tbl.RawSetString("isdst", BoolValue(osIsDST(t)))
}

func (co *Thread) dateIntField(tbl *Table, key string, def, delta int64) int64 {
	v := co.getTable(TableValue(tbl), StringValue(key))
	if v.IsNil() {
		if def < 0 {
			co.runtimeError("field '%s' missing in date table", key)
		}
		return def
	}
	nv, ok := co.numberValue(v)
	if !ok {
		co.runtimeError("field '%s' is not an integer", key)
	}
	iv, ok := nv.AsInteger()
	if !ok {
		co.runtimeError("field '%s' is not an integer", key)
	}
	if iv >= 0 {
		if iv-delta > osMaxInt32 {
			co.runtimeError("field '%s' is out-of-bound", key)
		}
	} else {
		if osMinInt32+delta > iv {
			co.runtimeError("field '%s' is out-of-bound", key)
		}
	}
	return iv - delta
}

func (co *Thread) dateBoolField(tbl *Table, key string) int {
	v := co.getTable(TableValue(tbl), StringValue(key))
	if v.IsNil() {
		return -1
	}
	if v.Truthy() {
		return 1
	}
	return 0
}

func (co *Thread) osTimeFromTable(tbl *Table) time.Time {
	year := co.dateIntField(tbl, "year", -1, 1900) + 1900
	month := co.dateIntField(tbl, "month", -1, 1) + 1
	day := co.dateIntField(tbl, "day", -1, 0)
	hour := co.dateIntField(tbl, "hour", 12, 0)
	minute := co.dateIntField(tbl, "min", 0, 0)
	sec := co.dateIntField(tbl, "sec", 0, 0)
	isdst := co.dateBoolField(tbl, "isdst")
	tt := time.Date(int(year), time.Month(int(month)), int(day),
		int(hour), int(minute), int(sec), 0, time.Local)
	if isdst >= 0 && osIsDST(tt) != (isdst == 1) {
		want := isdst == 1
		// At a DST fold two instants have the same wall-clock time. Try the
		// neighbouring instants so an explicit isdst selection can be honored.
		for _, delta := range []time.Duration{time.Hour, -time.Hour} {
			cand := tt.Add(delta)
			if osIsDST(cand) == want && osSameLocalFields(cand, tt) {
				tt = cand
				break
			}
		}
	}
	return tt
}

// ---------------------------------------------------------------------------
// os library functions
// ---------------------------------------------------------------------------

func osClock(co *Thread, args []Value) []Value {
	return []Value{FloatValue(time.Since(co.state.startTime).Seconds())}
}

func osDate(co *Thread, args []Value) []Value {
	format := co.optStringArg(args, 1, "%c")
	sec := time.Now().Unix()
	if len(args) >= 2 && !args[1].IsNil() {
		sec = co.checkIntegerArg(args, 2)
	}
	utc := false
	if strings.HasPrefix(format, "!") {
		utc = true
		format = format[1:]
	}
	var t time.Time
	if utc {
		t = time.Unix(sec, 0).UTC()
	} else {
		t = time.Unix(sec, 0).In(time.Local)
	}
	if !osYearFits(t.Year()) {
		co.runtimeError("date result cannot be represented in this installation")
	}
	if format == "*t" {
		tbl := NewTable()
		setLuaDateFields(tbl, t)
		return []Value{TableValue(tbl)}
	}
	return []Value{StringValue(osStrftime(co, t, format))}
}

func osTime(co *Thread, args []Value) []Value {
	if len(args) == 0 || args[0].IsNil() {
		return []Value{IntValue(time.Now().Unix())}
	}
	tbl := co.checkTable(args, 1)
	tt := co.osTimeFromTable(tbl)
	if !osYearFits(tt.Year()) {
		co.runtimeError("time result cannot be represented in this installation")
	}
	setLuaDateFields(tbl, tt)
	return []Value{IntValue(tt.Unix())}
}

func osDifftime(co *Thread, args []Value) []Value {
	t1 := co.checkIntegerArg(args, 1)
	t2 := co.checkIntegerArg(args, 2)
	return []Value{FloatValue(float64(t1) - float64(t2))}
}

func osExecute(co *Thread, args []Value) []Value {
	if len(args) == 0 || args[0].IsNil() {
		return []Value{BoolValue(true)}
	}
	cmdstr := co.checkStringArg(args, 1)
	cmd := exec.Command("sh", "-c", cmdstr)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	err := cmd.Run()
	return co.execResult(err, cmd.ProcessState)
}

func osExit(co *Thread, args []Value) []Value {
	code := 0
	if len(args) > 0 {
		v := args[0]
		switch {
		case v.IsNil():
			code = 0
		case v.typ == TBool:
			if v.Bool() {
				code = 0
			} else {
				code = 1
			}
		default:
			code = int(co.checkIntegerArg(args, 1))
		}
	}
	os.Exit(code)
	return nil
}

func osGetenv(co *Thread, args []Value) []Value {
	name := co.checkStringArg(args, 1)
	if v, ok := os.LookupEnv(name); ok {
		return []Value{StringValue(v)}
	}
	return []Value{Nil}
}

func osRemove(co *Thread, args []Value) []Value {
	filename := co.checkStringArg(args, 1)
	if err := os.Remove(filename); err != nil {
		return co.fileErr(filename, err)
	}
	return []Value{BoolValue(true)}
}

func osRename(co *Thread, args []Value) []Value {
	from := co.checkStringArg(args, 1)
	to := co.checkStringArg(args, 2)
	if err := os.Rename(from, to); err != nil {
		return co.fileErr("", err)
	}
	return []Value{BoolValue(true)}
}

func osTmpname(co *Thread, args []Value) []Value {
	f, err := os.CreateTemp("", "lua_*")
	if err != nil {
		co.runtimeError("unable to generate a unique filename")
	}
	name := f.Name()
	_ = f.Close()
	_ = os.Remove(name)
	return []Value{StringValue(name)}
}

func osSetlocale(co *Thread, args []Value) []Value {
	hasLocale := false
	locale := ""
	if len(args) >= 1 && !args[0].IsNil() {
		locale = co.checkStringArg(args, 1)
		hasLocale = true
	}
	if len(args) >= 2 && !args[1].IsNil() {
		cat := co.checkStringArg(args, 2)
		switch cat {
		case "all", "collate", "ctype", "monetary", "numeric", "time":
		default:
			co.argError(2, fmt.Sprintf("invalid option '%s'", cat))
		}
	}
	if !hasLocale {
		return []Value{StringValue("C")}
	}
	switch locale {
	case "", "C", "POSIX":
		return []Value{StringValue("C")}
	}
	return []Value{Nil}
}

// ---------------------------------------------------------------------------
// strftime style formatting
// ---------------------------------------------------------------------------

var osWeekdayAbbr = [...]string{"Sun", "Mon", "Tue", "Wed", "Thu", "Fri", "Sat"}
var osWeekdayFull = [...]string{"Sunday", "Monday", "Tuesday", "Wednesday", "Thursday", "Friday", "Saturday"}
var osMonthAbbr = [...]string{"Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"}
var osMonthFull = [...]string{"January", "February", "March", "April", "May", "June", "July", "August", "September", "October", "November", "December"}

func osValidOneChar(c byte) bool {
	return strings.IndexByte("aAbBcCdDeFgGhHIjmMnprRStTuUVwWxXyYzZ%", c) >= 0
}

func osValidTwoChar(mod, c byte) bool {
	switch mod {
	case 'E':
		return strings.IndexByte("cCxXyY", c) >= 0
	case 'O':
		return strings.IndexByte("deHImMSuUVwWy", c) >= 0
	}
	return false
}

func osStrftime(co *Thread, t time.Time, format string) string {
	var b strings.Builder
	i := 0
	for i < len(format) {
		c := format[i]
		if c != '%' {
			b.WriteByte(c)
			i++
			continue
		}
		j := i + 1
		if j >= len(format) {
			co.argError(1, "invalid conversion specifier '%"+format[j:]+"'")
		}
		if format[j] == 'E' || format[j] == 'O' {
			if j+1 < len(format) && osValidTwoChar(format[j], format[j+1]) {
				b.WriteString(osFormatSpec(t, format[j:j+2]))
				i = j + 2
				continue
			}
			co.argError(1, "invalid conversion specifier '%"+format[j:]+"'")
		}
		if osValidOneChar(format[j]) {
			b.WriteString(osFormatSpec(t, format[j:j+1]))
			i = j + 1
			continue
		}
		co.argError(1, "invalid conversion specifier '%"+format[j:]+"'")
	}
	return b.String()
}

func osFormatSpec(t time.Time, spec string) string {
	if len(spec) == 2 {
		spec = spec[1:]
	}
	wd := int(t.Weekday()) // 0 = Sunday
	year := t.Year()
	mon := int(t.Month())
	day := t.Day()
	hour := t.Hour()
	minute := t.Minute()
	sec := t.Second()
	isoYear, isoWeek := t.ISOWeek()
	switch spec[0] {
	case 'a':
		return osWeekdayAbbr[wd]
	case 'A':
		return osWeekdayFull[wd]
	case 'b', 'h':
		return osMonthAbbr[mon-1]
	case 'B':
		return osMonthFull[mon-1]
	case 'c':
		return fmt.Sprintf("%s %s %2d %02d:%02d:%02d %d",
			osWeekdayAbbr[wd], osMonthAbbr[mon-1], day, hour, minute, sec, year)
	case 'C':
		return fmt.Sprintf("%02d", year/100)
	case 'd':
		return fmt.Sprintf("%02d", day)
	case 'D':
		return fmt.Sprintf("%02d/%02d/%02d", mon, day, ((year%100)+100)%100)
	case 'e':
		return fmt.Sprintf("%2d", day)
	case 'F':
		return fmt.Sprintf("%d-%02d-%02d", year, mon, day)
	case 'g':
		return fmt.Sprintf("%02d", ((isoYear%100)+100)%100)
	case 'G':
		return strconv.Itoa(isoYear)
	case 'H':
		return fmt.Sprintf("%02d", hour)
	case 'I':
		h := hour % 12
		if h == 0 {
			h = 12
		}
		return fmt.Sprintf("%02d", h)
	case 'j':
		return fmt.Sprintf("%03d", t.YearDay())
	case 'm':
		return fmt.Sprintf("%02d", mon)
	case 'M':
		return fmt.Sprintf("%02d", minute)
	case 'n':
		return "\n"
	case 'p':
		if hour < 12 {
			return "AM"
		}
		return "PM"
	case 'r':
		h := hour % 12
		if h == 0 {
			h = 12
		}
		ap := "AM"
		if hour >= 12 {
			ap = "PM"
		}
		return fmt.Sprintf("%02d:%02d:%02d %s", h, minute, sec, ap)
	case 'R':
		return fmt.Sprintf("%02d:%02d", hour, minute)
	case 'S':
		return fmt.Sprintf("%02d", sec)
	case 't':
		return "\t"
	case 'T', 'X':
		return fmt.Sprintf("%02d:%02d:%02d", hour, minute, sec)
	case 'u':
		if wd == 0 {
			wd = 7
		}
		return strconv.Itoa(wd)
	case 'U':
		yday0 := t.YearDay() - 1
		return fmt.Sprintf("%02d", (yday0+7-wd)/7)
	case 'V':
		return fmt.Sprintf("%02d", isoWeek)
	case 'w':
		return strconv.Itoa(wd)
	case 'W':
		yday0 := t.YearDay() - 1
		return fmt.Sprintf("%02d", (yday0+7-((wd+6)%7))/7)
	case 'x':
		return fmt.Sprintf("%02d/%02d/%02d", mon, day, ((year%100)+100)%100)
	case 'y':
		return fmt.Sprintf("%02d", ((year%100)+100)%100)
	case 'Y':
		return strconv.Itoa(year)
	case 'z':
		_, off := t.Zone()
		sign := byte('+')
		if off < 0 {
			sign = '-'
			off = -off
		}
		hh := off / 3600
		mm := (off % 3600) / 60
		return fmt.Sprintf("%c%02d%02d", sign, hh, mm)
	case 'Z':
		name, _ := t.Zone()
		return name
	case '%':
		return "%"
	}
	return ""
}

// ---------------------------------------------------------------------------
// setup
// ---------------------------------------------------------------------------

func (s *State) openOS() {
	osTable := NewTable()
	s.setTableFunc(osTable, "clock", osClock)
	s.setTableFunc(osTable, "date", osDate)
	s.setTableFunc(osTable, "difftime", osDifftime)
	s.setTableFunc(osTable, "execute", osExecute)
	s.setTableFunc(osTable, "exit", osExit)
	s.setTableFunc(osTable, "getenv", osGetenv)
	s.setTableFunc(osTable, "remove", osRemove)
	s.setTableFunc(osTable, "rename", osRename)
	s.setTableFunc(osTable, "setlocale", osSetlocale)
	s.setTableFunc(osTable, "time", osTime)
	s.setTableFunc(osTable, "tmpname", osTmpname)
	s.global.RawSetString("os", TableValue(osTable))
	s.setLoaded("os", TableValue(osTable))
}
