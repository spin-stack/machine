// SPDX-License-Identifier: Apache-2.0

package machine

import (
	"bytes"
	"slices"
	"strings"
	"testing"
)

// kernelSpace is the kernel's isspace for the bytes of a command line (lib/ctype.c): the six
// ASCII spaces and 0xa0, which Latin-1 calls a non-breaking space and the kernel splits on, and
// which UTF-8 puts inside other characters.
func kernelSpace(b byte) bool {
	switch b {
	case ' ', '\t', '\n', '\v', '\f', '\r', 0xa0:
		return true
	}
	return false
}

// kernelParam is one parameter as the kernel reads it: a name, and a value when it has one.
type kernelParam struct {
	name, val string
	hasVal    bool
}

// kernelReads is the parameters the kernel reads from line, in order, up to the "--" that hands
// the rest to init: lib/cmdline.c's next_arg, as kernel/params.c's parse_args calls it, over a
// line cut where the kernel cuts it: at COMMAND_LINE_SIZE less its NUL, and at the first NUL, which
// ends the string every reader after setup_arch's copy takes it as. It is written from the kernel's
// source and not from validate, so that it is the oracle validate is held to.
func kernelReads(line string) []kernelParam {
	b := []byte(line)
	if len(b) > maxCmdline-1 {
		b = b[:maxCmdline-1]
	}
	if i := bytes.IndexByte(b, 0); i >= 0 {
		b = b[:i]
	}
	skip := func(i int) int {
		for i < len(b) && kernelSpace(b[i]) {
			i++
		}
		return i
	}
	var out []kernelParam
	for at := skip(0); at < len(b); {
		start, inQuote, quoted := at, false, false
		if b[at] == '"' {
			start++
			inQuote, quoted = true, true
		}
		i, equals := start, -1
		for ; i < len(b); i++ {
			if kernelSpace(b[i]) && !inQuote {
				break
			}
			if equals < 0 && b[i] == '=' && i > start {
				equals = i
			}
			if b[i] == '"' {
				inQuote = !inQuote
			}
		}
		end := i
		// next_arg cuts a closing quote off what it read when the parameter or its value opened one.
		cut := func(s []byte) []byte {
			if len(s) > 0 && s[len(s)-1] == '"' {
				return s[:len(s)-1]
			}
			return s
		}
		p := kernelParam{}
		if equals < 0 {
			name := b[start:end]
			if quoted {
				name = cut(name)
			}
			p.name = string(name)
		} else {
			p.name, p.hasVal = string(b[start:equals]), true
			val := b[equals+1 : end]
			if len(val) > 0 && val[0] == '"' {
				val = cut(val[1:])
			} else if quoted {
				val = cut(val)
			}
			p.val = string(val)
		}
		if !p.hasVal && p.name == "--" {
			break
		}
		out = append(out, p)
		at = skip(end)
	}
	return out
}

func (p kernelParam) String() string {
	if p.hasVal {
		return p.name + "=" + p.val
	}
	return p.name
}

// asWritten is line split at the kernel's spaces and nowhere else: each parameter as its caller wrote
// it, before the kernel's reading takes a quote off, stops at a "--", or cuts the line short.
func asWritten(line string) []string {
	var out []string
	start := -1
	for i := 0; i <= len(line); i++ {
		if i == len(line) || kernelSpace(line[i]) {
			if start >= 0 {
				out = append(out, line[start:i])
			}
			start = -1
		} else if start < 0 {
			start = i
		}
	}
	return out
}

// What each Lockdown puts on the line, and nothing else may set: the lockdown level and the two
// keyrings, by the names the kernel reads them under.
var lockdownReads = map[Lockdown]map[string]string{
	LockdownConfidentiality: {"lockdown": "confidentiality"},
	LockdownShirudo:         {"bpf.keyring_unsealed": "1", "dm_verity.keyring_unsealed": "1"},
	LockdownKernel:          {},
}

// A command line validate lets through is one the kernel reads as written: every parameter on it,
// in order, none cut short by a NUL or COMMAND_LINE_SIZE, none ended early by a "--" or merged by
// a quote. Its console and root are on it, its init is the last thing the kernel reads, and the
// lockdown and keyrings are its Lockdown's, written once, by String and by nothing in Extra. Each
// of these is a guest told something other than what its caller wrote, and nothing in the guest
// says so.
//
// Extra may name a root=, console=, init= or rdinit= of its own, and the kernel then keeps that one
// (Cmdline.Extra): the property holds the fields to being read as written, not to winning.
//
// size, when not 0, pads the line with one more parameter to that many bytes.
func FuzzTheKernelReadsAValidCmdlineAsWritten(f *testing.F) {
	for _, seed := range []struct {
		console, init, root, extra string
		lockdown                   uint8
		size                       uint16
	}{
		{"ttyS0", "/sbin/init", "/dev/vda", "quiet", 0, 0},
		{"", "", "", "", 1, 0},
		{"ttyS0", "/sbin/init", "/dev/vda", "systemd.log_level=warning", 2, 0},
		// The longest line the kernel keeps, and one byte past it, which it cuts from init's end.
		{"ttyS0", "/sbin/init", "/dev/vda", "", 0, maxCmdline - 1},
		{"ttyS0", "/sbin/init", "/dev/vda", "", 0, maxCmdline},
		// A quote opens a value the kernel reads across spaces and takes off where it starts one.
		{"ttyS0", `"/sbin/init`, "", "", 0, 0},
		{`ttyS0"`, "/sbin/init", "/dev/vda", "", 0, 0},
		{"ttyS0", "/sbin/init", `/dev/vda"`, "", 0, 0},
		{"ttyS0", "/sbin/init", "/dev/vda", `a="b`, 0, 0},
		// Quoted, a parameter's name hides from a reading that splits on spaces alone.
		{"ttyS0", "/sbin/init", "", `"bpf.keyring_unsealed=1"`, 0, 0},
		{"ttyS0", "/sbin/init", "", `"lockdown=none"`, 1, 0},
		{"ttyS0", "/sbin/init", "", `"--"`, 0, 0},
		// U+00A0 is 0xc2 0xa0 in UTF-8, and the kernel splits on the 0xa0.
		{"ttyS0", "/sbin/init x", "", "", 0, 0},
		{"ttyS0", "/sbin/init", "", "quiet --", 0, 0},
		// The kernel reads up to the first NUL, and the lockdown comes after every field but init.
		{"ttyS0\x00", "/sbin/init", "/dev/vda", "", 0, 0},
		{"ttyS0", "/sbin/init", "/dev/vda\x00", "", 0, 0},
		{"ttyS0", "/sbin/init\x00", "/dev/vda", "", 1, 0},
		{"ttyS0", "/sbin/init", "/dev/vda", "quiet\x00", 0, 0},
		// Extra overriding a field: the kernel keeps the later one, which the property allows.
		{"ttyS0", "/sbin/init", "/dev/vda", "root=/dev/vdb", 0, 0},
		{"ttyS0", "/sbin/init", "/dev/vda", "console=hvc0", 0, 0},
		{"ttyS0", "", "/dev/vda", "init=/bin/sh", 0, 0},
		{"ttyS0", "/sbin/init", "/dev/vda", "rdinit=/bin/sh", 0, 0},
	} {
		f.Add(seed.console, seed.init, seed.root, seed.extra, seed.lockdown, seed.size)
	}
	f.Fuzz(func(t *testing.T, console, init, root, extra string, lockdown uint8, size uint16) {
		c := Cmdline{Console: console, Init: init, Root: root, Lockdown: Lockdown(lockdown % 3)}
		if extra != "" {
			c.Extra = []string{extra}
		}
		if pad := int(size) - len(c.String()) - 1; size != 0 && pad >= 3 {
			c.Extra = append(c.Extra, "p="+strings.Repeat("x", pad-2))
		}
		if c.validate() != nil {
			return
		}
		line := c.String()
		if len(line) > maxCmdline-1 {
			t.Fatalf("%d bytes validated, and the kernel keeps %d", len(line), maxCmdline-1)
		}
		read := kernelReads(line)
		var got []string
		for _, p := range read {
			got = append(got, p.String())
		}
		if want := asWritten(line); !slices.Equal(got, want) {
			t.Fatalf("validated, and the kernel reads %q from %q, not %q", got, line, want)
		}
		for _, want := range []kernelParam{{"console", c.Console, true}, {"root", c.Root, true}} {
			if want.val != "" && !slices.Contains(read, want) {
				t.Errorf("%s validated, and the kernel reads no such parameter from %q", want, line)
			}
		}
		if want := (kernelParam{"init", c.Init, true}); c.Init != "" && read[len(read)-1] != want {
			t.Errorf("%s validated, and the kernel reads %s last from %q", want, read[len(read)-1], line)
		}
		want := lockdownReads[c.Lockdown]
		for _, name := range []string{"lockdown", "bpf.keyring_unsealed", "dm_verity.keyring_unsealed"} {
			var vals []string
			for _, p := range read {
				if strings.ReplaceAll(p.name, "-", "_") == name {
					vals = append(vals, p.String())
				}
			}
			var wantVals []string
			if w, set := want[name]; set {
				wantVals = []string{name + "=" + w}
			}
			if !slices.Equal(vals, wantVals) {
				t.Errorf("lockdown %s validated, and the kernel reads %q from %q, not %q", c.Lockdown, vals, line, wantVals)
			}
		}
	})
}
