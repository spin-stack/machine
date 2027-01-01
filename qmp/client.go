// SPDX-License-Identifier: Apache-2.0

// Package qmp is QEMU's machine protocol as this module speaks it: one client per monitor
// connection, safe for every goroutine of its caller, and commands that are values with Go types
// for what they send and what they answer.
//
// A command is defined once, in this module, beside the code that understands it (Command says
// how), and a caller outside the module sends what the module defines. `spin-machine-dev verify
// qemu` holds every definition to the schema of the QEMU it verified, so a bump that renames,
// drops or deprecates a member fails there, not in a VM weeks later.
//
// The package reads no clock and opens nothing. The caller's context bounds each call, and the
// caller hands over the connection: spin's storage agent, which may hold no socket or clock of its
// own, is to speak QMP through this package over a transport it injects (spin-stack/spin#1506; it
// has a client of its own today, #1062).
package qmp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net"
	"sync"
	"sync/atomic"
	"syscall"

	"github.com/spin-stack/machine/internal/qmpdef"
)

// Command is one QMP command: its name and the Go types of its arguments and its answer. Only
// this module defines commands; outside it, a Command is one the module gave out, or the zero
// value, which Do refuses.
type Command[A, R any] = qmpdef.Command[A, R]

// None is the arguments of a command that takes none, sent as no arguments at all, and the
// answer of one that answers {}.
type None struct{}

// capabilities leaves QMP's negotiation mode, which is all a client may do before it. No
// capability is asked for: out-of-band commands would let QEMU answer out of order, which ids
// would survive and nothing here needs.
var capabilities = qmpdef.Define[None, None]("qmp_capabilities")

// Client is a connection to one QEMU monitor. It is safe for concurrent use: each command carries
// an id, and one reader goroutine owns the connection's input and hands each answer to the call
// with that id, and each event to Last, to whoever Expects it, and to the Observer.
//
// The reader is the only goroutine a Client starts, and it ends when the connection does.
type Client struct {
	conn    Conn
	obs     Observer
	version Version
	// turn is held by the call whose line is on the wire, so lines and their descriptors do not
	// interleave. A channel, not a mutex, so a call waiting for its turn still ends with its ctx.
	turn chan struct{}

	mu      sync.Mutex
	pending map[uint64]chan answer // each removed by its call when it returns: a late answer is dropped
	// heldFor is the command, by id, that sent a descriptor QEMU may not have taken yet. It holds
	// turn until QEMU answers it, and the reader lets turn go then; 0 is none.
	heldFor uint64
	waiters []*waiter // Expect's, each removed when matched or stopped
	last    map[string]json.RawMessage
	closing bool

	done chan struct{} // closed when the reader ends
	err  error         // why it ended, set before done is closed
}

// lastID is the id of the last command any connection of this process sent. QEMU answers a command
// its client left behind on the next connection to the monitor (QEMU 10.2.1, #1100), so ids are
// numbered across connections, never one used twice by a process, and from a random point, so
// that a process does not number from 1 as the one before it did. Below 2^52, an id QEMU and any
// JSON reader keep exact.
var lastID = func() *atomic.Uint64 {
	var id atomic.Uint64
	id.Store(rand.Uint64N(1 << 52))
	return &id
}()

// answer is what the reader hands a call: what QEMU returned, or its refusal.
type answer struct {
	ret json.RawMessage
	err *Error
}

// Version is the QEMU at the other end, as its greeting says.
type Version struct {
	Major, Minor, Micro int
	Package             string
}

// maxEarly bounds the lines New passes over before the greeting. QEMU was seen to write one, and has
// only the time between two steps of one thread for more; a hostile one may write without end.
const maxEarly = 1024

// New reads QEMU's greeting from c and leaves negotiation mode, both within ctx: a connection
// still silent when ctx ends is closed, which bounds the handshake without a clock here. ctx
// bounds only the handshake; the client lives until Close or the connection's end. On an error, c
// is closed.
//
// An event that came before the greeting (greeted) reaches Last and o as any other does.
func New(ctx context.Context, c Conn, o Observer) (*Client, error) {
	stop := context.AfterFunc(ctx, func() { _ = c.Close() })
	q := &Client{
		conn:    c,
		obs:     o,
		turn:    make(chan struct{}, 1),
		pending: map[uint64]chan answer{},
		last:    map[string]json.RawMessage{},
		done:    make(chan struct{}),
	}
	greeted := make(chan error, 1) // the reader's one word of the greeting
	go func() {
		in := bufio.NewReader(c)
		err := q.greeted(in)
		greeted <- err
		if err == nil {
			q.read(in)
		}
	}()
	if err := <-greeted; err != nil {
		stop()
		_ = c.Close()
		return nil, fmt.Errorf("reading QEMU's greeting: %w", cause(ctx, err))
	}
	if _, err := Do(ctx, q, capabilities, None{}); err != nil {
		stop()
		_ = q.Close()
		return nil, fmt.Errorf("leaving QMP's negotiation mode: %w", cause(ctx, err))
	}
	if !stop() {
		// ctx ended as the handshake did, and has closed c.
		return nil, fmt.Errorf("leaving QMP's negotiation mode: %w", ctx.Err())
	}
	return q, nil
}

// greeted reads up to QEMU's greeting, which is not always the first line. One thread of QEMU takes
// a connection and then greets it, and in between another may write there, as to a client that had
// been greeted: an event, which is this client's as well, or the answer to a command that the
// client before left behind, which is nobody's (tcp_chr_connect in chardev/char-socket.c and
// monitor_qmp_event in monitor/qmp.c, QEMU 11.2.0).
func (c *Client) greeted(in *bufio.Reader) error {
	for range maxEarly + 1 {
		line, err := readLine(in)
		if err != nil {
			return err
		}
		var greeting struct {
			QMP *struct {
				Version struct {
					QEMU    Version `json:"qemu"`
					Package string  `json:"package"`
				} `json:"version"`
			} `json:"QMP"`
		}
		if json.Unmarshal(line, &greeting) == nil && greeting.QMP != nil {
			c.version = greeting.QMP.Version.QEMU
			c.version.Package = words(greeting.QMP.Version.Package)
			return nil
		}
		if known, err := c.take(line); !known {
			return errors.Join(fmt.Errorf("the monitor said %.80q in its place", line), err)
		}
	}
	return fmt.Errorf("the monitor said more than %d lines in its place", maxEarly)
}

// cause is err in the caller's words when the caller's ctx is what ended it: a read cut by the
// connection closing says only that it was closed.
func cause(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

// Version is the QEMU at the other end, from its greeting.
func (c *Client) Version() Version { return c.version }

// Close ends the connection, and returns once the reader has stopped: no Observer hook or match
// runs after it, so it must not be called from one. Every call and wait still in flight returns
// ErrClosed. The machine runs on: a monitor's client leaving is nothing to QEMU.
func (c *Client) Close() error {
	c.mu.Lock()
	closing := c.closing
	c.closing = true
	c.mu.Unlock()
	if closing {
		<-c.done
		return nil
	}
	err := c.conn.Close()
	<-c.done
	if !errors.Is(c.err, ErrClosed) {
		return nil // the connection had ended already, and closed itself
	}
	return err
}

// Done is closed when the connection has ended: by Close, by QEMU, or by a line QEMU sent that
// could not be read.
func (c *Client) Done() <-chan struct{} { return c.done }

// Err is why the connection ended, once Done is closed, and nil before: ErrClosed after Close,
// io.EOF when QEMU closed it, ErrLineTooLong, an event too long, or a line that is not JSON.
func (c *Client) Err() error {
	select {
	case <-c.done:
		return c.err
	default:
		return nil
	}
}

// closed is the error of a call or wait the connection's end cut short.
func (c *Client) closed() error {
	if errors.Is(c.err, ErrClosed) {
		return ErrClosed
	}
	return fmt.Errorf("%w: %w", ErrClosed, c.err)
}

// Error is QEMU refusing a command, in its own words, the first 1 KiB of each.
type Error struct {
	Command string
	Class   string // GenericError, CommandNotFound, DeviceNotFound, ...
	Desc    string
}

func (e *Error) Error() string { return e.Command + ": " + e.Class + ": " + e.Desc }

// ErrClosed is a call or wait the connection's end cut short. It wraps why the connection ended
// when that was not Close.
var ErrClosed = errors.New("qmp: the monitor connection ended")

// Do sends cmd with args and returns QEMU's answer, decoded. ctx bounds the wait, not QEMU: a call
// that gives up leaves its command to run, and its answer, when it comes, is dropped.
//
// The Observer's Command hook, when set, wraps the call. A command whose arguments carry a File
// sends its descriptor with the line.
func Do[A, R any](ctx context.Context, c *Client, cmd Command[A, R], args A) (r R, err error) {
	name := cmd.Name()
	if name == "" {
		return r, errors.New("qmp: a Command no definition made has no name to send")
	}
	if c.obs.Command != nil {
		var end func(error)
		ctx, end = c.obs.Command(ctx, name)
		defer func() { end(err) }()
	}
	ret, err := c.call(ctx, name, args)
	if err != nil {
		return r, err
	}
	if err := json.Unmarshal(ret, &r); err != nil {
		return r, fmt.Errorf("decoding what %s answered: %w", name, err)
	}
	return r, nil
}

// carriesFile is arguments that hand QEMU a descriptor with the command. Its method is unexported
// on purpose: add-fd is the one command that takes a descriptor, and both the machine and spin's
// storage agent send it, so its arguments are this package's to define.
type carriesFile interface{ file() File }

type request struct {
	Execute   string `json:"execute"`
	Arguments any    `json:"arguments,omitempty"`
	ID        uint64 `json:"id"`
}

func (c *Client) call(ctx context.Context, name string, args any) (json.RawMessage, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	var f File
	if a, ok := args.(carriesFile); ok {
		f = a.file()
	}
	if _, ok := args.(None); ok {
		args = nil // QEMU refuses "arguments": null
	}

	c.mu.Lock()
	select {
	case <-c.done:
		c.mu.Unlock()
		return nil, fmt.Errorf("%s: %w", name, c.closed())
	default:
	}
	id := lastID.Add(1) // mutate-exempt: any step numbers a process's commands apart, each once
	got := make(chan answer, 1)
	c.pending[id] = got
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
	}()

	line, err := json.Marshal(request{Execute: name, Arguments: args, ID: id})
	if err != nil {
		return nil, fmt.Errorf("encoding %s: %w", name, err)
	}
	select {
	case c.turn <- struct{}{}:
	case <-ctx.Done():
		return nil, fmt.Errorf("%s: %w", name, ctx.Err())
	case <-c.done:
		return nil, fmt.Errorf("%s: %w", name, c.closed())
	}
	if f == nil {
		err = c.conn.WriteLine(ctx, append(line, '\n'), nil)
		<-c.turn
	} else {
		// QEMU keeps the last descriptor it received on a connection, and closes it when the next
		// arrives (chardev/char-socket.c, tcp_chr_recv). A line cut in two by the socket may reach
		// QEMU's command parser together with the next line's descriptor, so nothing else is sent
		// until QEMU has answered this command and taken its own: the reader lets the turn go then,
		// even if this call has given up by then. Set before the write, which QEMU may answer
		// before WriteLine returns.
		c.mu.Lock()
		c.heldFor = id
		c.mu.Unlock()
		if err = c.conn.WriteLine(ctx, append(line, '\n'), f); err != nil {
			c.release(id)
		}
	}
	if err != nil {
		return nil, c.unsent(ctx, name, err)
	}

	var a answer
	select {
	case a = <-got:
	case <-ctx.Done():
		return nil, fmt.Errorf("%s: %w", name, ctx.Err())
	case <-c.done:
		// QEMU answers quit and then goes: an answer that came before the end is the answer.
		select {
		case a = <-got:
		default:
			return nil, fmt.Errorf("%s: %w", name, c.closed())
		}
	}
	if a.err != nil {
		a.err.Command = name
		return nil, a.err
	}
	return a.ret, nil
}

// unsent is the error of a command whose line could not be written, which is ErrClosed beside the
// write's own when the connection has ended or is being closed, as Close promises.
//
// A write that found the connection gone (QEMU's end closed, or this one) may return before the
// reader has read the end, which it does once it has read what QEMU said before going: a
// SHUTDOWN, an answer. So the call waits for the reader, within ctx, and is then the connection's
// end like any other call it cut short: Quit counts on it.
func (c *Client) unsent(ctx context.Context, name string, err error) error {
	if errors.Is(err, syscall.EPIPE) || errors.Is(err, syscall.ECONNRESET) || errors.Is(err, net.ErrClosed) {
		select {
		case <-c.done:
		case <-ctx.Done():
		}
	}
	select {
	case <-c.done:
		return fmt.Errorf("sending %s: %w: %w", name, c.closed(), err)
	default:
	}
	c.mu.Lock()
	closing := c.closing
	c.mu.Unlock()
	if closing {
		return fmt.Errorf("sending %s: %w: %w", name, ErrClosed, err)
	}
	return fmt.Errorf("sending %s: %w", name, err)
}

// message is any line QEMU writes but its greeting: an answer, which carries the id of the
// command it answers, or an event.
type message struct {
	Event  string          `json:"event"`
	Data   json.RawMessage `json:"data"`
	ID     *uint64         `json:"id"`
	Return json.RawMessage `json:"return"`
	Error  *struct {
		Class string `json:"class"`
		Desc  string `json:"desc"`
	} `json:"error"`
}

// read owns the connection's input until it ends. Nothing it does queues: an event goes to Last,
// to the waits that match it and to the Observer before the next line is read, so a QEMU that
// floods the monitor slows the reader, and the socket holds QEMU back.
func (c *Client) read(in *bufio.Reader) {
	for {
		line, err := readLine(in)
		if err == nil {
			_, err = c.take(line)
		}
		if err != nil {
			c.end(err)
			return
		}
	}
}

// take handles one line, and says whether it is an event or an answer: all that QEMU writes but its
// greeting.
func (c *Client) take(line []byte) (known bool, err error) {
	var m message
	if err := json.Unmarshal(line, &m); err != nil {
		return false, fmt.Errorf("reading a line from QEMU: %w", err)
	}
	switch {
	case m.Event != "" && len(line) > maxEvent:
		return false, fmt.Errorf("qmp: QEMU sent an event longer than %d bytes", maxEvent)
	case m.Event != "" && m.Data == nil:
		// QEMU leaves data out of an event that has no members: STOP, RESUME, POWERDOWN.
		c.event(m.Event, json.RawMessage("{}"))
	case m.Event != "":
		c.event(m.Event, m.Data)
	case m.ID != nil:
		a := answer{ret: m.Return}
		if m.Error != nil {
			a = answer{err: &Error{Class: words(m.Error.Class), Desc: words(m.Error.Desc)}}
		}
		c.answer(*m.ID, a)
	default:
		return false, nil
	}
	return true, nil
}

func (c *Client) answer(id uint64, a answer) {
	c.release(id)
	c.mu.Lock()
	got, ok := c.pending[id]
	delete(c.pending, id)
	c.mu.Unlock()
	if ok {
		got <- a
	}
}

// release lets the turn go if the command id holds it for its descriptor. An answer with an id
// that holds nothing, which a hostile QEMU may send as often as it likes, takes nothing.
func (c *Client) release(id uint64) {
	c.mu.Lock()
	held := id != 0 && id == c.heldFor
	if held {
		c.heldFor = 0
	}
	c.mu.Unlock()
	if held {
		<-c.turn
	}
}

func (c *Client) end(err error) {
	c.mu.Lock()
	if c.closing {
		err = ErrClosed
	}
	c.err = err
	c.mu.Unlock()
	// A line over the bound, or one that is not JSON, ends a connection the caller still holds.
	// Closed before done, so whoever Done wakes finds the connection gone, not still open.
	_ = c.conn.Close()
	close(c.done)
}
