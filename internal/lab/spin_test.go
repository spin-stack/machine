// SPDX-License-Identifier: Apache-2.0

package lab

import (
	"bytes"
	"reflect"
	"strings"
	"testing"

	xssh "golang.org/x/crypto/ssh"

	"github.com/spin-stack/machine/machine"
)

// fill sets every leaf of v to a value that is not its zero.
func fill(v reflect.Value) {
	switch v.Kind() {
	case reflect.Struct:
		for i := range v.NumField() {
			if v.Type().Field(i).IsExported() {
				fill(v.Field(i))
			}
		}
	case reflect.String:
		v.SetString("x")
	case reflect.Int:
		v.SetInt(7)
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Array:
		fill(v.Index(0))
	case reflect.Uint8:
		v.SetUint(7)
	case reflect.Slice:
		s := reflect.MakeSlice(v.Type(), 1, 1)
		fill(s.Index(0))
		v.Set(s)
	default:
		panic("fill: a machine.Spec leaf of kind " + v.Kind().String())
	}
}

// Every field of a machine.Spec spin's runner writes is one the lab boots as spin made it, one the
// tree's release decides and is held to, or drift that stops the experiment: a field machine.Spec
// gains is drift until the lab boots it, so the lab never boots a machine spin did not make.
func TestEveryFieldOfASpinMachineIsBootedOrRefused(t *testing.T) {
	var made machine.Spec
	fill(reflect.ValueOf(&made).Elem())
	made.Cmdline.Quiet = !machine.DefaultCmdline().Quiet // the command line's defaults are the release's
	booted := map[string]bool{}
	for _, f := range spinFields(made, machine.Spec{}, "") {
		if f.drift == "" {
			booted[f.name] = true
		}
	}
	want := map[string]bool{"Initrd": true, "BootCPUs": true, "MaxCPUs": true, "Memory.BaseMB": true, "Memory.CeilingMB": true,
		"HotplugDisks": true, "Places": true, "Cmdline.Init": true, "Cmdline.Extra": true, "Cmdline.Lockdown": true,
		"TPM.Kernel": true, "TPM.Initrd": true}
	if !reflect.DeepEqual(booted, want) {
		t.Errorf("against a release that sets nothing, the fields booted as spin set them are %v, not %v", booted, want)
	}
	// What the release decides is drift only where it differs from the tree's.
	released := made
	released.TPM.SWTPM = "x"
	released.Cmdline.Console, released.Cmdline.Quiet, released.Cmdline.LogLevel = machine.DefaultCmdline().Console, machine.DefaultCmdline().Quiet, machine.DefaultCmdline().LogLevel
	var drift []string
	for _, f := range spinFields(released, made, "x") {
		if f.drift != "" {
			drift = append(drift, f.name)
		}
	}
	for _, d := range drift {
		if strings.HasPrefix(d, "QEMU") || d == "Kernel" || d == "Firmware" || d == "BIOS" || d == "CPU" || d == "CPUWithout" ||
			d == "Accel" || d == "TPM.SWTPM" || strings.HasPrefix(d, "Cmdline.Console") || d == "Cmdline.Quiet" || d == "Cmdline.LogLevel" {
			t.Errorf("%s is the tree's release's, and is drift where spin's is the same", d)
		}
	}
	// Each boot's own and what spin must leave alone are drift whenever spin sets them.
	for _, name := range []string{"VsockCID", "Monitors", "Console", "TPM.State", "NICs", "Restore", "Cmdline.Root"} {
		if !strings.Contains(strings.Join(drift, " "), name) {
			t.Errorf("%s set by spin is not drift: %v", name, drift)
		}
	}
}

// A tree's or a run's boot flag that spin's machine gives is refused, as spin-machine would boot
// the last one given; any other flag is the experiment's.
func TestAFlagSpinsMachineGivesIsNotGivenAgain(t *testing.T) {
	got := overriding([]string{"--append", "ftrace=x", "--lockdown=none", "--net", "-v", "--cpu=host"})
	want := []string{"--append is spin's, and the tree or the run gives its own", "--lockdown is spin's, and the tree or the run gives its own"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("overriding = %q, want %q", got, want)
	}
}

// The login to spin's machine is a certificate of the experiment's CA for spin's owner principal,
// the one spin's sshd lets in, and the CA is what the overlay installs as the user CA.
func TestTheLoginToSpinsMachineIsTheOwnersCertificate(t *testing.T) {
	k, err := NewKey()
	if err != nil {
		t.Fatal(err)
	}
	cert, ok := k.Certified().Signer.PublicKey().(*xssh.Certificate)
	if !ok {
		t.Fatal("the certified key offers no certificate")
	}
	checker := xssh.CertChecker{IsUserAuthority: func(a xssh.PublicKey) bool { return bytes.Equal(a.Marshal(), k.ca.Marshal()) }}
	// sshd reads root's principals from its AuthorizedPrincipalsFile: the user here is that principal.
	if _, err := checker.Authenticate(fakeConn{user: "spin-owner"}, cert); err != nil {
		t.Errorf("spin's sshd would refuse it: %v", err)
	}
	if !reflect.DeepEqual(cert.ValidPrincipals, []string{"spin-owner"}) {
		t.Errorf("principals %v", cert.ValidPrincipals)
	}
	if got := k.caEdit().Files["/etc/ssh/spin_user_ca.pub"]; got != string(xssh.MarshalAuthorizedKey(k.ca)) {
		t.Errorf("the overlay's user CA is %q", got)
	}
	if k.Signer == k.Certified().Signer {
		t.Error("certifying the key changed every login's")
	}
}

// fakeConn is the connection metadata CertChecker reads: who logs in.
type fakeConn struct {
	xssh.ConnMetadata
	user string
}

func (c fakeConn) User() string { return c.user }
