// SPDX-License-Identifier: GPL-3.0-only

package testutil

import (
	"bytes"
	"encoding/binary"
)

// NBTString encodes a string of NBT.
func NBTString(s string) []byte {
	return append(binary.BigEndian.AppendUint16(nil, uint16(len(s))), s...)
}

// NBTTag encodes a named tag.
func NBTTag(typ byte, name string, payload ...[]byte) []byte {
	return append(append([]byte{typ}, NBTString(name)...), bytes.Join(payload, nil)...)
}

// NBTCompound encodes a named compound tag.
func NBTCompound(name string, children ...[]byte) []byte {
	return append(NBTTag(10, name, children...), 0)
}

// NBTInt encodes an int of NBT, also a length.
func NBTInt(n int) []byte { return binary.BigEndian.AppendUint32(nil, uint32(n)) }

// LevelNBT is an uncompressed level.dat of version. It has a tag of every type
// around the version, including decoys with the same names at other levels.
func LevelNBT(version string) []byte {
	str, tag, compound, u32 := NBTString, NBTTag, NBTCompound, NBTInt
	return compound("",
		tag(8, "Name", str("decoy")),
		compound("Version", tag(8, "Name", str("decoy"))),
		compound("Data",
			tag(1, "byte", []byte{1}), tag(2, "short", []byte{1, 2}), tag(3, "int", u32(7)),
			tag(4, "long", make([]byte, 8)), tag(5, "float", make([]byte, 4)), tag(6, "double", make([]byte, 8)),
			tag(7, "bytes", u32(3), []byte{1, 2, 3}), tag(11, "ints", u32(2), make([]byte, 8)), tag(12, "longs", u32(2), make([]byte, 16)),
			tag(9, "empty", []byte{0}, u32(0)),
			tag(9, "strings", []byte{8}, u32(2), str("a"), str("b")),
			tag(9, "compounds", []byte{10}, u32(1), tag(8, "Name", str("decoy")), []byte{0}),
			tag(9, "lists", []byte{9}, u32(1), []byte{1}, u32(2), []byte{1, 2}),
			compound("Other", compound("Version", tag(8, "Name", str("decoy")))),
			compound("Version", tag(3, "Id", u32(5023)), tag(8, "Name", str(version)), tag(1, "Snapshot", []byte{0})),
			tag(8, "LevelName", str("Name")),
		),
	)
}
