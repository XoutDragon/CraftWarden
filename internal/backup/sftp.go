package backup

// The part of SFTP (version 3, what OpenSSH speaks) that backups need. The
// connection itself, with its encryption and sign in, is the ssh program's.

import (
	"bufio"
	"encoding/binary"
	"errors"
	"io"
	"slices"
	"time"
)

const (
	sftpInit     = 1
	sftpVersion  = 2
	sftpOpen     = 3
	sftpClose    = 4
	sftpRead     = 5
	sftpWrite    = 6
	sftpOpendir  = 11
	sftpReaddir  = 12
	sftpRemove   = 13
	sftpMkdir    = 14
	sftpStat     = 17
	sftpRename   = 18
	sftpStatus   = 101
	sftpHandle   = 102
	sftpData     = 103
	sftpName     = 104
	sftpAttrs    = 105
	sftpExtended = 200
	sftpReply    = 201

	openRead  = 0x01
	openWrite = 0x02
	openNew   = 0x08 // create
	openEmpty = 0x10 // truncate
	openExcl  = 0x20

	statusOK      = 0
	statusEOF     = 1
	statusNoFile  = 2
	statusDenied  = 3
	posixRename   = "posix-rename@openssh.com"
	statvfs       = "statvfs@openssh.com"
	fsync         = "fsync@openssh.com"
	maxName       = 255      // ours are far shorter; longer ones are passed over
	chunkSize     = 32 << 10 // every server takes this much at once
	chunksAhead   = 64       // sent before the first answer, so that distance costs little
	maxPacket     = 512 << 10
	maxDirEntries = 100_000
)

// sftpError is the other computer refusing one request. The connection is fine.
type sftpError struct {
	code    uint32
	message string
}

func (e sftpError) Error() string {
	switch e.code {
	case statusNoFile:
		return "there is no such file or folder on the other computer"
	case statusDenied:
		return "the other computer does not allow that; check the folder's permissions for this user"
	}
	// Its words, not trusted to be short or printable.
	msg := printable(e.message, 200)
	return "the other computer refused: " + msg + " (it may be out of room)"
}

func isNoFile(err error) bool {
	e, ok := errors.AsType[sftpError](err)
	return ok && e.code == statusNoFile
}

// localError is a failure on this side, so not one of the connection's.
type localError struct{ error }

var errBadAnswer = errors.New("the other computer sent an answer that makes no sense")

type sftpConn struct {
	w    io.Writer
	r    *bufio.Reader
	next uint32
	ext  map[string]bool
	// A server that stops answering while the line stays up is given up on:
	// stuck is called after idle without progress.
	idle  time.Duration
	stuck func()
}

// fields reads an answer's parts in order. After one that doesn't fit, the rest
// read as empty and bad is set.
type fields struct {
	b   []byte
	bad bool
}

func (f *fields) take(n int) []byte {
	if f.bad || n < 0 || n > len(f.b) {
		f.bad = true
		return nil
	}
	out := f.b[:n]
	f.b = f.b[n:]
	return out
}

func (f *fields) u32() uint32 {
	if b := f.take(4); b != nil {
		return binary.BigEndian.Uint32(b)
	}
	return 0
}

func (f *fields) u64() uint64 {
	if b := f.take(8); b != nil {
		return binary.BigEndian.Uint64(b)
	}
	return 0
}

func (f *fields) str() string { return string(f.take(int(f.u32()))) }

type fileAttrs struct {
	size uint64
	mode uint32
}

func (a fileAttrs) isDir() bool     { return a.mode&0o170000 == 0o040000 }
func (a fileAttrs) isRegular() bool { return a.mode&0o170000 == 0o100000 }

func (f *fields) attrs() (a fileAttrs) {
	flags := f.u32()
	if flags&1 != 0 {
		a.size = f.u64()
	}
	if flags&2 != 0 {
		f.take(8)
	}
	if flags&4 != 0 {
		a.mode = f.u32()
	}
	if flags&8 != 0 {
		f.take(8)
	}
	if flags&0x80000000 != 0 {
		for n := f.u32(); n > 0 && !f.bad; n-- {
			f.str()
			f.str()
		}
	}
	return a
}

func appendString(b []byte, s string) []byte {
	return append(binary.BigEndian.AppendUint32(b, uint32(len(s))), s...)
}

// newSFTP greets the server.
func newSFTP(w io.Writer, r io.Reader, idle time.Duration, stuck func()) (*sftpConn, error) {
	c := &sftpConn{w: w, r: bufio.NewReaderSize(r, 64<<10), idle: idle, stuck: stuck, ext: map[string]bool{}}
	if err := c.write(sftpInit, binary.BigEndian.AppendUint32(nil, 3)); err != nil {
		return nil, err
	}
	kind, body, err := c.read()
	if err != nil {
		return nil, err
	}
	f := &fields{b: body}
	if kind != sftpVersion || f.u32() < 3 {
		return nil, errBadAnswer
	}
	for len(f.b) > 0 && !f.bad {
		name := f.str()
		f.str()
		c.ext[name] = true
	}
	return c, nil
}

// watch gives up on the connection unless stop is called in time.
func (c *sftpConn) watch() (stop func()) {
	if c.stuck == nil {
		return func() {}
	}
	t := time.AfterFunc(c.idle, c.stuck)
	return func() { t.Stop() }
}

func (c *sftpConn) write(kind byte, body []byte) error {
	defer c.watch()()
	p := binary.BigEndian.AppendUint32(make([]byte, 0, 5+len(body)), uint32(1+len(body)))
	p = append(append(p, kind), body...)
	_, err := c.w.Write(p)
	return err
}

func (c *sftpConn) read() (byte, []byte, error) {
	defer c.watch()()
	var head [5]byte
	if _, err := io.ReadFull(c.r, head[:]); err != nil {
		// An end here is a lost connection, never the end of a file.
		if err == io.EOF {
			err = io.ErrUnexpectedEOF
		}
		return 0, nil, err
	}
	n := binary.BigEndian.Uint32(head[:4])
	if n < 1 || n > maxPacket {
		return 0, nil, errBadAnswer
	}
	body := make([]byte, n-1)
	if _, err := io.ReadFull(c.r, body); err != nil {
		if err == io.EOF {
			err = io.ErrUnexpectedEOF
		}
		return 0, nil, err
	}
	return head[4], body, nil
}

// send starts a request and returns its number.
func (c *sftpConn) send(kind byte, body []byte) (uint32, error) {
	c.next++
	return c.next, c.write(kind, append(binary.BigEndian.AppendUint32(nil, c.next), body...))
}

// receive reads the next answer: its kind, the request's number and the rest.
func (c *sftpConn) receive() (byte, uint32, *fields, error) {
	kind, body, err := c.read()
	if err != nil {
		return 0, 0, nil, err
	}
	f := &fields{b: body}
	id := f.u32()
	if f.bad {
		return 0, 0, nil, errBadAnswer
	}
	return kind, id, f, nil
}

// statusErr is nil for OK and the refusal otherwise.
func statusErr(f *fields) error {
	code := f.u32()
	if f.bad {
		return errBadAnswer
	}
	if code == statusOK {
		return nil
	}
	return sftpError{code, f.str()}
}

// call makes one request and waits for its answer, which must be of the kind
// wanted or a status. It must not be used while others are unanswered.
func (c *sftpConn) call(kind byte, body []byte, want byte) (*fields, error) {
	id, err := c.send(kind, body)
	if err != nil {
		return nil, err
	}
	got, gotID, f, err := c.receive()
	switch {
	case err != nil:
		return nil, err
	case gotID != id:
		return nil, errBadAnswer
	case got == sftpStatus:
		if err := statusErr(f); err != nil {
			return nil, err
		}
		if want != sftpStatus {
			return nil, errBadAnswer
		}
		return f, nil
	case got != want:
		return nil, errBadAnswer
	}
	return f, nil
}

func (c *sftpConn) simple(kind byte, body []byte) error {
	_, err := c.call(kind, body, sftpStatus)
	return err
}

func (c *sftpConn) open(name string, flags uint32) (string, error) {
	body := binary.BigEndian.AppendUint32(appendString(nil, name), flags)
	// New files are for this user only.
	body = binary.BigEndian.AppendUint32(body, 4)
	body = binary.BigEndian.AppendUint32(body, 0o600)
	f, err := c.call(sftpOpen, body, sftpHandle)
	if err != nil {
		return "", err
	}
	return f.str(), nil
}

func (c *sftpConn) close(handle string) error {
	return c.simple(sftpClose, appendString(nil, handle))
}

// sync has what was written to the file put on the other computer's disk, where
// its server can be asked to.
func (c *sftpConn) sync(handle string) error {
	if !c.ext[fsync] {
		return nil
	}
	return c.simple(sftpExtended, appendString(appendString(nil, fsync), handle))
}

func (c *sftpConn) stat(name string) (fileAttrs, error) {
	f, err := c.call(sftpStat, appendString(nil, name), sftpAttrs)
	if err != nil {
		return fileAttrs{}, err
	}
	a := f.attrs()
	if f.bad {
		return a, errBadAnswer
	}
	return a, nil
}

func (c *sftpConn) mkdir(name string) error {
	body := binary.BigEndian.AppendUint32(appendString(nil, name), 4)
	return c.simple(sftpMkdir, binary.BigEndian.AppendUint32(body, 0o700))
}

func (c *sftpConn) remove(name string) error { return c.simple(sftpRemove, appendString(nil, name)) }

// rename gives a file its name, replacing one that has it.
func (c *sftpConn) rename(from, to string) error {
	names := appendString(appendString(nil, from), to)
	if c.ext[posixRename] {
		return c.simple(sftpExtended, append(appendString(nil, posixRename), names...))
	}
	if err := c.remove(to); err != nil && !isNoFile(err) {
		return err
	}
	return c.simple(sftpRename, names)
}

// free is the room left for this user where name is, if the server can tell.
func (c *sftpConn) free(name string) (int64, bool) {
	if !c.ext[statvfs] {
		return 0, false
	}
	f, err := c.call(sftpExtended, appendString(appendString(nil, statvfs), name), sftpReply)
	if err != nil {
		return 0, false
	}
	f.u64() // bsize
	unit := f.u64()
	f.u64() // blocks
	f.u64() // bfree
	avail := f.u64()
	if f.bad || (unit != 0 && avail > (1<<62)/unit) {
		return 0, false
	}
	return int64(unit * avail), true
}

func (c *sftpConn) readDir(name string) ([]placeEntry, error) {
	f, err := c.call(sftpOpendir, appendString(nil, name), sftpHandle)
	if err != nil {
		return nil, err
	}
	handle := f.str()
	var out []placeEntry
	for seen := 0; ; {
		f, err := c.call(sftpReaddir, appendString(nil, handle), sftpName)
		if e, ok := errors.AsType[sftpError](err); ok && e.code == statusEOF {
			return out, c.close(handle)
		}
		if err != nil {
			return nil, err
		}
		n := f.u32()
		seen += int(n)
		if n == 0 || seen > maxDirEntries {
			return nil, errBadAnswer
		}
		for ; n > 0; n-- {
			entry := f.str()
			f.str() // the line a person would be shown
			a := f.attrs()
			if f.bad {
				return nil, errBadAnswer
			}
			if entry != "." && entry != ".." && len(entry) <= maxName && (a.isDir() || a.isRegular()) {
				out = append(out, placeEntry{entry, a.isDir(), int64(a.size)})
			}
		}
	}
}

// upload writes src to an open file and says how much it wrote.
func (c *sftpConn) upload(handle string, src io.Reader) (int64, error) {
	var offset int64
	waiting := map[uint32]bool{}
	answer := func() error {
		kind, id, f, err := c.receive()
		if err != nil {
			return err
		}
		if kind != sftpStatus || !waiting[id] {
			return errBadAnswer
		}
		delete(waiting, id)
		return statusErr(f)
	}
	buf := make([]byte, chunkSize)
	for done := false; !done; {
		n, err := io.ReadFull(src, buf)
		switch {
		case err == io.EOF || err == io.ErrUnexpectedEOF:
			done = true
		case err != nil:
			return offset, localError{err}
		}
		if n > 0 {
			body := binary.BigEndian.AppendUint64(appendString(nil, handle), uint64(offset))
			id, err := c.send(sftpWrite, appendString(body, string(buf[:n])))
			if err != nil {
				return offset, err
			}
			waiting[id] = true
			offset += int64(n)
		}
		for len(waiting) >= chunksAhead || (done && len(waiting) > 0) {
			if err := answer(); err != nil {
				return offset, err
			}
		}
	}
	return offset, nil
}

// sftpFile reads an open file from the start, asking for what comes next before
// it is wanted. Nothing else may use the connection until it is done with.
type sftpFile struct {
	c       *sftpConn
	handle  string
	asked   int64 // the offset of the next request
	ahead   int   // requests to keep unanswered; small files need few
	queue   []sftpChunk
	answers map[uint32]sftpAnswer
	rest    []byte
	err     error
}

type sftpChunk struct {
	id     uint32
	offset int64
}

type sftpAnswer struct {
	data []byte
	err  error
}

func (c *sftpConn) reader(handle string) *sftpFile {
	return &sftpFile{c: c, handle: handle, ahead: 1, answers: map[uint32]sftpAnswer{}}
}

func (f *sftpFile) Read(p []byte) (int, error) {
	for len(f.rest) == 0 {
		if f.err != nil {
			return 0, f.err
		}
		f.rest, f.err = f.chunk()
	}
	n := copy(p, f.rest)
	f.rest = f.rest[n:]
	return n, nil
}

// answer reads until the request has its answer.
func (f *sftpFile) answer(id uint32) (sftpAnswer, error) {
	for {
		if a, ok := f.answers[id]; ok {
			delete(f.answers, id)
			return a, nil
		}
		kind, got, body, err := f.c.receive()
		if err != nil {
			return sftpAnswer{}, err
		}
		if !slices.ContainsFunc(f.queue, func(q sftpChunk) bool { return q.id == got }) {
			return sftpAnswer{}, errBadAnswer
		}
		var a sftpAnswer
		switch kind {
		case sftpData:
			a.data = body.take(int(body.u32()))
			if body.bad || len(a.data) == 0 || len(a.data) > chunkSize {
				return a, errBadAnswer
			}
		case sftpStatus:
			if a.err = statusErr(body); a.err == nil {
				return a, errBadAnswer
			}
		default:
			return a, errBadAnswer
		}
		if _, twice := f.answers[got]; twice {
			return a, errBadAnswer
		}
		f.answers[got] = a
	}
}

// drain reads the answers still on the way, so that the connection can be used
// again.
func (f *sftpFile) drain() error {
	for len(f.queue) > 0 {
		if _, err := f.answer(f.queue[0].id); err != nil {
			return err
		}
		f.queue = f.queue[1:]
	}
	return nil
}

// chunk is the next piece of the file.
func (f *sftpFile) chunk() ([]byte, error) {
	for len(f.queue) < f.ahead {
		body := binary.BigEndian.AppendUint64(appendString(nil, f.handle), uint64(f.asked))
		id, err := f.c.send(sftpRead, binary.BigEndian.AppendUint32(body, chunkSize))
		if err != nil {
			return nil, err
		}
		f.queue = append(f.queue, sftpChunk{id, f.asked})
		f.asked += chunkSize
	}
	want := f.queue[0]
	a, err := f.answer(want.id)
	if err != nil {
		return nil, err
	}
	f.queue = f.queue[1:]
	f.ahead = min(f.ahead*2, chunksAhead)
	if e, ok := errors.AsType[sftpError](a.err); ok && e.code == statusEOF {
		return nil, io.EOF
	}
	if a.err != nil {
		return nil, a.err
	}
	// A short answer leaves a gap before what was asked for next: drop those
	// and ask again from where this one ended.
	if len(a.data) < chunkSize {
		if err := f.drain(); err != nil {
			return nil, err
		}
		f.asked = want.offset + int64(len(a.data))
	}
	return a.data, nil
}

// printable is at most n characters of another computer's words.
func printable(s string, n int) string {
	out := []rune{}
	for _, r := range s {
		if len(out) == n {
			break
		}
		if r < ' ' || r == 0x7f || r == '\ufffd' {
			r = ' '
		}
		out = append(out, r)
	}
	return string(out)
}
