package world

// A reader for the little of Minecraft's NBT format that a world's level.dat is
// read for. The file is a stranger's, so it is read as it is unpacked and only
// what is wanted is kept: however it is made, it takes next to no memory. How
// deep and how large it may be is limited too.

import (
	"bufio"
	"compress/gzip"
	"encoding/binary"
	"errors"
	"io"
)

const (
	maxNBT      = 32 << 20 // unpacked
	maxNBTDepth = 64
	maxNBTNodes = 1 << 20
)

var errNBT = errors.New("level.dat is damaged")

// level is what is read from a level.dat.
type level struct {
	name    string
	version string // the Minecraft that last saved it; "" if too old to say
	found   bool   // it has what every level.dat has
	alone   bool   // it was played in single-player
	player  []byte // the id of who did, 16 bytes, if it says
}

type nbtReader struct {
	in    *bufio.Reader
	nodes int
	level level
}

func (r *nbtReader) skip(n int64) error {
	if n < 0 || n > maxNBT {
		return errNBT
	}
	_, err := r.in.Discard(int(n))
	return err
}

func (r *nbtReader) byte() (byte, error) { return r.in.ReadByte() }

func (r *nbtReader) length() (int64, error) {
	var b [4]byte
	_, err := io.ReadFull(r.in, b[:])
	return int64(int32(binary.BigEndian.Uint32(b[:]))), err
}

// str reads a string. One longer than anything that is looked for is skipped,
// and reads as "".
func (r *nbtReader) str(longest int) (string, error) {
	var b [2]byte
	if _, err := io.ReadFull(r.in, b[:]); err != nil {
		return "", err
	}
	n := int(binary.BigEndian.Uint16(b[:]))
	if n > longest {
		return "", r.skip(int64(n))
	}
	text := make([]byte, n)
	_, err := io.ReadFull(r.in, text)
	return string(text), err
}

// widths are the sizes of the tags that have one, and of an array's elements.
var (
	widths  = map[byte]int64{1: 1, 2: 2, 3: 4, 4: 8, 5: 4, 6: 8}
	inArray = map[byte]int64{7: 1, 11: 4, 12: 8}
)

const (
	tagString   = 8
	tagList     = 9
	tagCompound = 10
	tagInts     = 11
)

// value reads one tag's payload. at is where it is, as names with slashes, or
// "" below anything that is looked for.
func (r *nbtReader) value(tag byte, depth int, at string) error {
	if r.nodes++; depth > maxNBTDepth || r.nodes > maxNBTNodes {
		return errNBT
	}
	if n, ok := widths[tag]; ok {
		return r.skip(n)
	}
	if n, ok := inArray[tag]; ok {
		count, err := r.length()
		if err != nil || count < 0 || count > maxNBT {
			return errNBT
		}
		// How a player's id is kept.
		if tag == tagInts && count == 4 && (at == "Data/singleplayer_uuid" || at == "Data/Player/UUID") {
			r.level.player = make([]byte, 16)
			_, err := io.ReadFull(r.in, r.level.player)
			return err
		}
		return r.skip(count * n)
	}
	switch tag {
	case tagString:
		switch at {
		case "Data/LevelName":
			text, err := r.str(maxLevelText)
			r.level.name = text
			return err
		case "Data/Version/Name":
			text, err := r.str(maxLevelText)
			r.level.version = text
			return err
		}
		_, err := r.str(0)
		return err
	case tagList:
		of, err := r.byte()
		if err != nil {
			return err
		}
		n, err := r.length()
		if err != nil {
			return err
		}
		for range max(n, 0) {
			if err := r.value(of, depth+1, ""); err != nil {
				return err
			}
		}
		return nil
	case tagCompound:
		for {
			t, err := r.byte()
			if err != nil || t == 0 {
				return err
			}
			inside := ""
			// The names that are looked for are all short.
			longest := 0
			if at != "" {
				longest = 32
			}
			name, err := r.str(longest)
			if err != nil {
				return err
			}
			if at == "." && name == "Data" {
				inside = "Data"
			} else if at != "" && at != "." && name != "" {
				inside = at + "/" + name
			}
			switch inside {
			case "Data/singleplayer_uuid", "Data/Player":
				r.level.alone = true
			case "Data":
				r.level.found = true
			case "Data/LevelName", "Data/Version", "Data/Version/Name", "Data/Player/UUID":
			default:
				inside = ""
			}
			if err := r.value(t, depth+1, inside); err != nil {
				return err
			}
		}
	}
	return errNBT
}

// maxLevelText is more than a world's name or version needs.
const maxLevelText = 1000

// readLevel reads a level.dat, which is gzipped.
func readLevel(in io.Reader) (level, error) {
	z, err := gzip.NewReader(in)
	if err != nil {
		return level{}, errNBT
	}
	limited := &io.LimitedReader{R: z, N: maxNBT + 1}
	r := &nbtReader{in: bufio.NewReader(limited)}
	if t, err := r.byte(); err != nil || t != tagCompound {
		return level{}, errNBT
	}
	if _, err := r.str(0); err != nil {
		return level{}, errNBT
	}
	if err := r.value(tagCompound, 0, "."); err != nil {
		return level{}, errNBT
	}
	// To the end, where a damaged file shows.
	if _, err := io.Copy(io.Discard, r.in); err != nil || limited.N == 0 || !r.level.found {
		return level{}, errNBT
	}
	return r.level, nil
}
