package backup

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
)

// answers is what a server would send, in order.
func answers(packets ...[]byte) *bytes.Reader {
	var all []byte
	for _, p := range packets {
		all = append(binary.BigEndian.AppendUint32(all, uint32(len(p))), p...)
	}
	return bytes.NewReader(all)
}

func answer(kind byte, id uint32, rest []byte) []byte {
	return append(binary.BigEndian.AppendUint32([]byte{kind}, id), rest...)
}

func TestSFTPAnswers(t *testing.T) {
	version := appendString(appendString(binary.BigEndian.AppendUint32([]byte{sftpVersion}, 3), fsync), "1")
	ok := binary.BigEndian.AppendUint32(nil, statusOK)

	// What is written is flushed where the server offers it.
	var sent bytes.Buffer
	c, err := newSFTP(&sent, answers(version, answer(sftpStatus, 1, ok)), 0, nil)
	must(t, err)
	must(t, c.sync("h"))
	if !strings.Contains(sent.String(), fsync) {
		t.Error("no flush was asked for")
	}
	// A connection that ends is not the end of a file.
	if _, err := c.stat("x"); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Error("a lost connection:", err)
	}

	// Names no file of ours has are passed over, not kept.
	entry := func(body []byte, name string) []byte {
		body = appendString(appendString(body, name), "")
		return binary.BigEndian.AppendUint32(binary.BigEndian.AppendUint32(body, 4), 0o100644)
	}
	names := entry(entry(binary.BigEndian.AppendUint32(nil, 2), strings.Repeat("a", 100_000)), "one.zip")
	c, err = newSFTP(io.Discard, answers(version,
		answer(sftpHandle, 1, appendString(nil, "h")),
		answer(sftpName, 2, names),
		answer(sftpStatus, 3, binary.BigEndian.AppendUint32(nil, statusEOF)),
		answer(sftpStatus, 4, ok)), 0, nil)
	must(t, err)
	got, err := c.readDir("x")
	must(t, err)
	if len(got) != 1 || got[0].name != "one.zip" {
		t.Error("listed", len(got))
	}
}

// Sizes in a destination's record are whatever its writer says; ones that would
// overflow a sum are refused.
func TestCopyRecordSizes(t *testing.T) {
	m, _ := testServer(t)
	d := folderDest(t, m, "disk")
	p := m.backups.openPlace(d)
	dir := destDir("0123456789abcdef", "abc")
	const id = "20260101-000000-abcdef"
	for _, huge := range []Meta{{ID: id, Bytes: 1 << 62, Files: 1, ZipSize: 10}, {ID: id, Bytes: 10, Files: 1, ZipSize: 1<<63 - 10}} {
		huge.SHA256 = strings.Repeat("0", 64)
		record, err := json.Marshal(sentRecord{huge, "x"})
		must(t, err)
		sum := sha256.Sum256(record)
		must(t, p.put(context.Background(), dir, id+".json", bytes.NewReader(record), int64(len(record)), hex.EncodeToString(sum[:])))
		if _, err := copyRecord(context.Background(), p, dir, id, huge.ZipSize); err == nil {
			t.Errorf("accepted %d and %d bytes", huge.Bytes, huge.ZipSize)
		}
	}
}
