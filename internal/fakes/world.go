package fakes

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"strconv"
)

// LevelDat is a level.dat saying which Minecraft saved the world.
func LevelDat(version string) []byte { return LevelWith(version, 0) }

// LevelWith is one that also holds that many things of no use, which is small
// on the disk and large once read.
func LevelWith(version string, useless int) []byte {
	var b bytes.Buffer
	str := func(s string) {
		_ = binary.Write(&b, binary.BigEndian, uint16(len(s)))
		b.WriteString(s)
	}
	b.WriteByte(10)
	str("")
	b.WriteByte(10)
	str("Data")
	b.WriteByte(8)
	str("LevelName")
	str("My Island")
	b.WriteByte(10)
	str("Version")
	b.WriteByte(8)
	str("Name")
	str(version)
	b.WriteByte(0)
	for i := range useless {
		b.WriteByte(10)
		str(strconv.FormatInt(int64(i), 16))
		b.Write([]byte{1, 0, 1, 'a', 1, 0})
	}
	b.Write([]byte{0, 0})
	var out bytes.Buffer
	z := gzip.NewWriter(&out)
	_, _ = z.Write(b.Bytes())
	_ = z.Close()
	return out.Bytes()
}
