// © 2026 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

// Package wire reads the binary values used by codecs and pipelines.
package wire

import (
	"encoding/binary"
	"fmt"
	"io"
	"math"
)

// Cursor reads a bounded part of a payload without copying it.
type Cursor struct {
	Data         []byte
	Offset       int
	Limit        int
	ElementsLeft uint32
}

func NewCursor(data []byte, maxElements uint32) Cursor {
	return Cursor{Data: data, Limit: len(data), ElementsLeft: maxElements}
}

func (c *Cursor) Remaining() int { return c.Limit - c.Offset }

// ConsumeElements charges a list or map against the remaining element budget.
func (c *Cursor) ConsumeElements(n uint32) bool {
	if n > c.ElementsLeft {
		return false
	}
	c.ElementsLeft -= n
	return true
}

// Bound restricts reads to the next size bytes of the current value.
func (c *Cursor) Bound(size uint32) error {
	if uint64(size) > uint64(c.Remaining()) {
		return io.ErrUnexpectedEOF
	}
	c.Limit = c.Offset + int(size)
	return nil
}

func (c *Cursor) ReadByte() (byte, error) {
	v, err := c.Take(1)
	if err != nil {
		return 0, err
	}
	return v[0], nil
}

func (c *Cursor) Bool() (bool, error) {
	b, err := c.ReadByte()
	if err != nil {
		return false, err
	}
	if b > 1 {
		return false, fmt.Errorf("invalid boolean tag %d", b)
	}
	return b == 1, nil
}

// ID reads a fixed-width method or constructor ID.
func (c *Cursor) ID() (uint32, error) {
	b, err := c.Take(4)
	if err != nil {
		return 0, err
	}
	return binary.LittleEndian.Uint32(b), nil
}

func (c *Cursor) F64() (float64, error) {
	b, err := c.Take(8)
	if err != nil {
		return 0, err
	}
	return math.Float64frombits(binary.LittleEndian.Uint64(b)), nil
}

func (c *Cursor) Take(n int) ([]byte, error) {
	if n < 0 || n > c.Remaining() {
		return nil, io.ErrUnexpectedEOF
	}
	v := c.Data[c.Offset : c.Offset+n]
	c.Offset += n
	return v, nil
}

func (c *Cursor) Bytes() ([]byte, error) {
	n, err := c.U32()
	if err != nil {
		return nil, err
	}
	return c.Take(int(n))
}

func (c *Cursor) Uvarint() (uint64, error) {
	v, n := binary.Uvarint(c.Data[c.Offset:c.Limit])
	return v, c.advance(n, "unsigned")
}

func (c *Cursor) Varint() (int64, error) {
	v, n := binary.Varint(c.Data[c.Offset:c.Limit])
	return v, c.advance(n, "signed")
}

func (c *Cursor) advance(n int, kind string) error {
	if n == 0 {
		return io.ErrUnexpectedEOF
	}
	if n < 0 {
		return fmt.Errorf("%s varint overflows 64 bits", kind)
	}
	c.Offset += n
	return nil
}

func (c *Cursor) U32() (uint32, error) {
	v, err := c.Uvarint()
	if err != nil {
		return 0, err
	}
	if v > math.MaxUint32 {
		return 0, fmt.Errorf("unsigned integer %d overflows u32", v)
	}
	return uint32(v), nil
}
