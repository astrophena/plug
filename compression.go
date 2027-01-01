// © 2026 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

package plug

import (
	"encoding/binary"
	"fmt"
	"math"
	"sync"

	"github.com/klauspost/compress/zstd"
)

const (
	compressionThreshold = 1 << 10
	zstdWindowSize       = 1 << 20
)

type compressionPool struct {
	encoders sync.Pool
	decoders sync.Pool
}

type frameCompression struct {
	pool    *compressionPool
	encoder *zstd.Encoder
	decoder *zstd.Decoder
}

func (c *frameCompression) compress(dst, payload []byte) ([]byte, error) {
	if len(payload) < compressionThreshold {
		return dst[:0], nil
	}

	enc := c.encoder
	if c.pool != nil {
		enc, _ = c.pool.encoders.Get().(*zstd.Encoder)
	}
	if enc == nil {
		var err error
		enc, err = zstd.NewWriter(nil,
			zstd.WithEncoderLevel(zstd.SpeedFastest),
			zstd.WithWindowSize(zstdWindowSize),
			zstd.WithEncoderConcurrency(1),
		)
		if err != nil {
			return nil, fmt.Errorf("plug: initialize zstd: %w", err)
		}
		if c.pool == nil {
			c.encoder = enc
		}
	}
	if c.pool != nil {
		defer c.pool.encoders.Put(enc)
	}

	// A nonempty destination avoids zstd's input-sized allocation.
	dst = binary.AppendUvarint(dst[:0], uint64(len(payload)))
	return enc.EncodeAll(payload, dst), nil
}

func (c *frameCompression) decompress(payload []byte, maximum uint64) ([]byte, error) {
	size, n := binary.Uvarint(payload)
	if n <= 0 {
		return nil, fmt.Errorf("plug: invalid compressed payload size")
	}
	if size == 0 || size > maximum {
		return nil, fmt.Errorf("plug: decompressed payload size %d exceeds maximum %d", size, maximum)
	}

	dec := c.decoder
	if c.pool != nil {
		dec, _ = c.pool.decoders.Get().(*zstd.Decoder)
	}
	if dec == nil {
		var err error
		dec, err = zstd.NewReader(nil,
			zstd.WithDecodeAllCapLimit(true),
			zstd.WithDecoderMaxMemory(math.MaxUint32),
			zstd.WithDecoderMaxWindow(zstdWindowSize),
			zstd.WithDecoderConcurrency(1),
		)
		if err != nil {
			return nil, fmt.Errorf("plug: initialize zstd: %w", err)
		}
		if c.pool == nil {
			c.decoder = dec
		}
	}
	if c.pool != nil {
		defer c.pool.decoders.Put(dec)
	}

	result, err := dec.DecodeAll(payload[n:], make([]byte, 0, int(size)))
	if err != nil {
		return nil, fmt.Errorf("plug: decompress frame: %w", err)
	}
	if len(result) != int(size) {
		return nil, fmt.Errorf("plug: decompressed payload has %d bytes, want %d", len(result), size)
	}
	return result, nil
}

func (c *frameCompression) close() {
	if c.decoder != nil {
		c.decoder.Close()
		c.decoder = nil
	}
	// EncodeAll is synchronous and does not start a streaming encoder.
	c.encoder = nil
}
