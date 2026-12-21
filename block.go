/*
 * Copyright 2021 National Library of Norway.
 *
 * Licensed under the Apache License, Version 2.0 (the "License");
 * you may not use this file except in compliance with the License.
 * You may obtain a copy of the License at
 *
 *       http://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing, software
 * distributed under the License is distributed on an "AS IS" BASIS,
 * WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 * See the License for the specific language governing permissions and
 * limitations under the License.
 */

package gowarc

import (
	"errors"
	"io"

	"github.com/nationallibraryofnorway/gowarc/v6/internal/diskbuffer"
)

// Block is the interface used to represent the content of a WARC record as specified by the WARC specification:
// https://iipc.github.io/warc-specifications/specifications/warc-format/warc-1.1/#warc-record-content-block
//
// A Block might be cached or non-cached. Calling RawBytes or BlockDigest more than once will fail if the block is not
// cached.
//
// NOTE: Blocks are not required to be thread safe.
type Block interface {
	// RawBytes returns the bytes of the Block
	RawBytes() (io.Reader, error)
	// BlockDigest returns the computed digest. If a deferred read of a cached
	// block fails, it returns an empty string and a later call can retry.
	BlockDigest() string
	Size() int64
	IsCached() bool
	Cache() error
	io.Closer
}

// PayloadBlock is a Block with a well-defined payload.
//
// Ref: https://iipc.github.io/warc-specifications/specifications/warc-format/warc-1.1/#warc-record-payload
type PayloadBlock interface {
	Block
	// For HTTP blocks, PayloadBytes returns the entity body with chunk framing and trailers
	// removed. Content encodings such as gzip are preserved.
	PayloadBytes() (io.Reader, error)
	// For chunked HTTP blocks, PayloadDigest hashes only the chunk data.
	// It returns an empty string if the payload digest cannot be determined.
	PayloadDigest() string
}

// ProtocolHeaderBlock is a Block with a well-defined protocol header e.g. http response
type ProtocolHeaderBlock interface {
	// ProtocolHeaderBytes returns the raw bytes from the protocol's header.
	ProtocolHeaderBytes() []byte
}

func newGenericBlock(opts *warcRecordOptions, r io.Reader, d *digest) *genericBlock {
	return &genericBlock{opts: opts, rawBytes: r, blockDigest: d}
}

type genericBlock struct {
	rawBytes          io.Reader
	lazyBuffer        diskbuffer.Buffer // Aliases rawBytes when hashing is deferred.
	blockDigestString string
	opts              *warcRecordOptions
	blockDigest       *digest
	resourceDigest    *digest
	filterReader      *digestFilterReader
}

// Assert that genericBlock implements the Block interface
var _ Block = (*genericBlock)(nil)

func (block *genericBlock) IsCached() bool {
	_, ok := block.rawBytes.(io.Seeker)
	return ok
}

func (block *genericBlock) Cache() error {
	if block.IsCached() {
		return nil
	}

	r := block.rawBytes
	lazy := block.opts.errSpec == ErrIgnore && !block.opts.addMissingDigest &&
		block.filterReader == nil && block.resourceDigest == nil
	if !lazy {
		var err error
		r, err = block.RawBytes()
		if err != nil {
			return err
		}
	}
	buf := diskbuffer.New(block.opts.bufferOptions...)
	_, err := buf.ReadFrom(r)
	if c, ok := block.rawBytes.(io.Closer); ok {
		_ = c.Close()
	}
	if lazy {
		block.lazyBuffer = buf
	} else {
		block.blockDigestString = block.blockDigest.format()
	}
	block.rawBytes = buf
	return err
}

func (block *genericBlock) Close() error {
	if c, ok := block.rawBytes.(io.Closer); ok {
		return c.Close()
	}
	return nil
}

// A resource can declare different algorithms for the same bytes.
func (block *genericBlock) digestReader() *digestFilterReader {
	if d := block.resourceDigest; d != nil && d.name != block.blockDigest.name {
		return newDigestFilterReader(block.rawBytes, block.blockDigest, d)
	}
	return newDigestFilterReader(block.rawBytes, block.blockDigest)
}

func (block *genericBlock) RawBytes() (io.Reader, error) {
	if buf := block.lazyBuffer; buf != nil {
		return io.NewSectionReader(buf, 0, buf.Size()), nil
	}
	if block.filterReader == nil {
		block.filterReader = block.digestReader()
		return block.filterReader, nil
	}

	if block.blockDigestString == "" {
		block.BlockDigest()
	}

	if !block.IsCached() {
		return nil, errContentReAccessed
	}

	if _, err := block.rawBytes.(io.Seeker).Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	return newDigestFilterReader(block.rawBytes), nil
}

func (block *genericBlock) BlockDigest() string {
	if block.blockDigestString == "" {
		if buf := block.lazyBuffer; buf != nil {
			size := buf.Size()
			n, err := io.Copy(block.blockDigest, io.NewSectionReader(buf, 0, size))
			if err != nil || n != size {
				block.blockDigest.Reset()
				block.blockDigest.count = 0
				return ""
			}
		} else {
			if block.filterReader == nil {
				block.filterReader = block.digestReader()
			}
			_, _ = io.Copy(io.Discard, block.filterReader)
		}
		block.blockDigestString = block.blockDigest.format()
	}
	return block.blockDigestString
}

func (block *genericBlock) Size() int64 {
	if buf := block.lazyBuffer; buf != nil {
		return buf.Size()
	}
	block.BlockDigest()
	return block.blockDigest.count
}

var errContentReAccessed = errors.New("gowarc.Block: tried to access content twice")
