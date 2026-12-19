// SPDX-License-Identifier: Apache-2.0

// tpmcheck is what boot:tpm (boot/tpm_test.go) runs inside a guest to use its TPM as shirudo does:
// through /dev/tpmrm0, an ECDSA P-256 primary in the owner hierarchy, a PCR extended and an NV index
// written. It prints one line, SPIN-TPM followed by what a restored or rebooted guest has to read
// back the same: the primary's public point (made again from the seed in the TPM's state), PCR 16
// and the index. The image has no tpm2-tools, and a static Go binary needs nothing from it.
//
//	tpmcheck write   extend PCR 16, write random bytes to the index (defined first if missing), print
//	tpmcheck read    print
//	tpmcheck log     print the firmware's event log, each event and whether the PCRs replay to it
//	tpmcheck platform  print whether the platform hierarchy is closed to the guest
//	tpmcheck session  print whether a session saved in one open of /dev/tpmrm0 loads in another
//
// Diagnostic input, never part of a release.
package main

import (
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"

	"github.com/google/go-tpm/tpm2"
	"github.com/google/go-tpm/tpm2/transport"
	"github.com/google/go-tpm/tpm2/transport/linuxtpm"
)

// index is the NV index written, in the owner range; pcr is the debug PCR, which nothing else in
// the guest extends.
const (
	index tpm2.TPMHandle = 0x01500719
	pcr                  = 16
	size                 = 32
)

func main() {
	open := func() (transport.TPMCloser, error) { return linuxtpm.Open("/dev/tpmrm0") }
	os.Exit(check(os.Args[1:], os.Stdout, os.Stderr, open)) // mutate-exempt: main runs in no test; check is TestTpmcheckSaysAFailureByItsStatus
}

// check is tpmcheck run with args, its exit status: 0 having printed the TPM's line, 1 having
// printed SPIN-TPM-FAILED and why, 2 for arguments it does not take. open is the guest's TPM.
func check(args []string, out, errs io.Writer, open func() (transport.TPMCloser, error)) int {
	if len(args) != 1 || !slices.Contains([]string{"write", "read", "log", "platform", "session"}, args[0]) {
		_, _ = fmt.Fprintln(errs, "usage: tpmcheck write|read|log|platform|session")
		return 2
	}
	tpm, err := open()
	if err != nil {
		_, _ = fmt.Fprintf(out, "SPIN-TPM-FAILED opening /dev/tpmrm0: %v\n", err)
		return 1
	}
	defer func() { _ = tpm.Close() }()
	var line string
	switch args[0] {
	case "log":
		line, err = readLog(tpm)
	case "platform":
		line, err = platform(tpm)
	case "session":
		line, err = session(tpm, open)
	default:
		line, err = run(tpm, args[0] == "write")
	}
	if err != nil {
		_, _ = fmt.Fprintf(out, "SPIN-TPM-FAILED %v\n", err)
		return 1
	}
	_, _ = fmt.Fprintln(out, line)
	return 0
}

// eventLog is where Linux exports the firmware's log, under securityfs.
const eventLog = "/sys/kernel/security/tpm0/binary_bios_measurements"

func readLog(tpm transport.TPM) (string, error) {
	b, err := os.ReadFile(eventLog)
	if err != nil {
		return "", err
	}
	return checkLog(tpm, b)
}

// platform is whether the guest holds platform authority, as the firmware leaves it: a
// TPM2_HierarchyChangeAuth of the platform hierarchy with the empty auth a TPM starts with, which
// changes it to that same empty auth. A closed hierarchy refuses it (TPM_RC_HIERARCHY).
func platform(tpm transport.TPM) (string, error) {
	_, err := tpm2.HierarchyChangeAuth{
		AuthHandle: tpm2.AuthHandle{Handle: tpm2.TPMRHPlatform, Auth: tpm2.PasswordAuth(nil)},
	}.Execute(tpm)
	switch {
	case err == nil:
		return "SPIN-TPM-PLATFORM open", nil
	case errors.Is(err, tpm2.TPMRCHierarchy):
		return "SPIN-TPM-PLATFORM closed", nil
	}
	return "", fmt.Errorf("asking for platform authority: %w", err)
}

// session is what the kernel's resource manager makes of a policy session of owner's. other is
// refused when a second open cannot use it. saved is loaded when owner saves it and closes, and the
// second open then loads it and uses it, as one process leaves a session to the next; it is lost when
// the close destroyed it, as kernel/patches/0035 did.
func session(owner transport.TPMCloser, open func() (transport.TPMCloser, error)) (string, error) {
	second, err := open()
	if err != nil {
		return "", fmt.Errorf("opening /dev/tpmrm0 twice: %w", err)
	}
	defer func() { _ = second.Close() }()
	started, err := tpm2.StartAuthSession{
		TPMKey: tpm2.TPMRHNull, Bind: tpm2.TPMRHNull, NonceCaller: tpm2.TPM2BNonce{Buffer: make([]byte, sha256.Size)},
		SessionType: tpm2.TPMSEPolicy, Symmetric: tpm2.TPMTSymDef{Algorithm: tpm2.TPMAlgNull}, AuthHash: tpm2.TPMAlgSHA256,
	}.Execute(owner)
	if err != nil {
		return "", fmt.Errorf("starting a policy session: %w", err)
	}
	use := func() error {
		_, err := tpm2.PolicyGetDigest{PolicySession: started.SessionHandle}.Execute(second)
		return err
	}
	other := "allowed"
	if err := use(); errors.Is(err, tpm2.TPMRCReferenceH0) {
		other = "refused"
	} else if err != nil {
		return "", fmt.Errorf("using another open's session: %w", err)
	}
	// Nothing uses the TPM between the save and the close: another open's command would have the
	// kernel save owner's contexts, find this one gone and forget it.
	saved, err := tpm2.ContextSave{SaveHandle: started.SessionHandle}.Execute(owner)
	if err != nil {
		return "", fmt.Errorf("saving the session: %w", err)
	}
	if err := owner.Close(); err != nil {
		return "", fmt.Errorf("closing the session's open: %w", err)
	}
	if _, err := (tpm2.ContextLoad{Context: saved.Context}).Execute(second); errors.Is(err, tpm2.TPMRCHandle) {
		return "SPIN-TPM-SESSION saved=lost other=" + other, nil
	} else if err != nil {
		return "", fmt.Errorf("loading the saved session: %w", err)
	}
	if err := use(); err != nil {
		return "", fmt.Errorf("using the loaded session: %w", err)
	}
	return "SPIN-TPM-SESSION saved=loaded other=" + other, nil
}

// run is the line tpmcheck prints, after writing first when write is set.
func run(tpm transport.TPM, write bool) (string, error) {
	x, err := primary(tpm)
	if err != nil {
		return "", err
	}
	if write {
		if err := extend(tpm); err != nil {
			return "", err
		}
		if err := writeIndex(tpm); err != nil {
			return "", err
		}
	}
	value, err := readPCR(tpm)
	if err != nil {
		return "", err
	}
	nv, err := readIndex(tpm)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("SPIN-TPM p256=%x pcr16=%x nv=%s", x, value, nv), nil
}

// primary makes the template of shirudo's NV writer (util/tpm.c, TPM_WRITER_ATTRS) under the owner
// hierarchy, an unrestricted ECDSA P-256 signing key, and returns its public point's x: the same
// seed makes the same key.
func primary(tpm transport.TPM) ([]byte, error) {
	template := tpm2.TPMTPublic{
		Type:    tpm2.TPMAlgECC,
		NameAlg: tpm2.TPMAlgSHA256,
		ObjectAttributes: tpm2.TPMAObject{
			FixedTPM: true, FixedParent: true, SensitiveDataOrigin: true, UserWithAuth: true, NoDA: true, SignEncrypt: true,
		},
		Parameters: tpm2.NewTPMUPublicParms(tpm2.TPMAlgECC, &tpm2.TPMSECCParms{
			Symmetric: tpm2.TPMTSymDefObject{Algorithm: tpm2.TPMAlgNull},
			Scheme: tpm2.TPMTECCScheme{
				Scheme:  tpm2.TPMAlgECDSA,
				Details: tpm2.NewTPMUAsymScheme(tpm2.TPMAlgECDSA, &tpm2.TPMSSigSchemeECDSA{HashAlg: tpm2.TPMAlgSHA256}),
			},
			CurveID: tpm2.TPMECCNistP256,
			KDF:     tpm2.TPMTKDFScheme{Scheme: tpm2.TPMAlgNull},
		}),
	}
	rsp, err := tpm2.CreatePrimary{PrimaryHandle: tpm2.TPMRHOwner, InPublic: tpm2.New2B(template)}.Execute(tpm)
	if err != nil {
		return nil, fmt.Errorf("making a P-256 primary: %w", err)
	}
	defer func() { _, _ = tpm2.FlushContext{FlushHandle: rsp.ObjectHandle}.Execute(tpm) }()
	pub, err := rsp.OutPublic.Contents()
	if err != nil {
		return nil, err
	}
	point, err := pub.Unique.ECC()
	if err != nil {
		return nil, err
	}
	return point.X.Buffer, nil
}

func extend(tpm transport.TPM) error {
	d := sha256.Sum256([]byte("spin-stack/machine#719"))
	_, err := tpm2.PCRExtend{
		PCRHandle: tpm2.AuthHandle{Handle: tpm2.TPMHandle(pcr), Auth: tpm2.PasswordAuth(nil)},
		Digests:   tpm2.TPMLDigestValues{Digests: []tpm2.TPMTHA{{HashAlg: tpm2.TPMAlgSHA256, Digest: d[:]}}},
	}.Execute(tpm)
	if err != nil {
		return fmt.Errorf("extending PCR %d: %w", pcr, err)
	}
	return nil
}

func readPCR(tpm transport.TPM) ([]byte, error) {
	rsp, err := tpm2.PCRRead{PCRSelectionIn: tpm2.TPMLPCRSelection{PCRSelections: []tpm2.TPMSPCRSelection{
		{Hash: tpm2.TPMAlgSHA256, PCRSelect: tpm2.PCClientCompatible.PCRs(pcr)},
	}}}.Execute(tpm)
	if err != nil {
		return nil, fmt.Errorf("reading PCR %d: %w", pcr, err)
	}
	if len(rsp.PCRValues.Digests) != 1 {
		return nil, fmt.Errorf("reading PCR %d: %d digests", pcr, len(rsp.PCRValues.Digests))
	}
	return rsp.PCRValues.Digests[0].Buffer, nil
}

// named is the index as a handle with its name, which a command on it needs, or ok false when it is
// not defined.
func named(tpm transport.TPM) (tpm2.NamedHandle, bool, error) {
	rsp, err := tpm2.NVReadPublic{NVIndex: index}.Execute(tpm)
	if errors.Is(err, tpm2.TPMRCHandle) {
		return tpm2.NamedHandle{}, false, nil
	}
	if err != nil {
		return tpm2.NamedHandle{}, false, fmt.Errorf("reading NV index %#x: %w", index, err)
	}
	return tpm2.NamedHandle{Handle: index, Name: rsp.NVName}, true, nil
}

func writeIndex(tpm transport.TPM) error {
	h, ok, err := named(tpm)
	if err != nil {
		return err
	}
	if !ok {
		_, err := tpm2.NVDefineSpace{
			AuthHandle: tpm2.TPMRHOwner,
			PublicInfo: tpm2.New2B(tpm2.TPMSNVPublic{
				NVIndex: index, NameAlg: tpm2.TPMAlgSHA256, DataSize: size,
				Attributes: tpm2.TPMANV{OwnerWrite: true, OwnerRead: true, NT: tpm2.TPMNTOrdinary, NoDA: true},
			}),
		}.Execute(tpm)
		if err != nil {
			return fmt.Errorf("defining NV index %#x: %w", index, err)
		}
		if h, _, err = named(tpm); err != nil {
			return err
		}
	}
	data := make([]byte, size)
	if _, err := rand.Read(data); err != nil {
		return err
	}
	_, err = tpm2.NVWrite{AuthHandle: tpm2.TPMRHOwner, NVIndex: h, Data: tpm2.TPM2BMaxNVBuffer{Buffer: data}}.Execute(tpm)
	if err != nil {
		return fmt.Errorf("writing NV index %#x: %w", index, err)
	}
	return nil
}

func readIndex(tpm transport.TPM) (string, error) {
	h, ok, err := named(tpm)
	if err != nil || !ok {
		return "none", err
	}
	rsp, err := tpm2.NVRead{AuthHandle: tpm2.TPMRHOwner, NVIndex: h, Size: size}.Execute(tpm)
	if err != nil {
		return "", fmt.Errorf("reading NV index %#x: %w", index, err)
	}
	return fmt.Sprintf("%x", rsp.Data.Buffer), nil
}
