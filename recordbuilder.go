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
	"slices"
	"strconv"
	"time"

	"github.com/nationallibraryofnorway/gowarc/v7/internal/diskbuffer"
)

type WarcRecordBuilder interface {
	io.Writer
	io.StringWriter
	io.ReaderFrom
	io.Closer
	AddWarcHeader(name string, value string)
	AddWarcHeaderInt(name string, value int)
	AddWarcHeaderInt64(name string, value int64)
	AddWarcHeaderTime(name string, value time.Time)
	Build() (record WarcRecord, validation []error, err error)
	Size() int64
	SetRecordType(recordType RecordType)
}

type recordBuilder struct {
	ordered      bool
	opts         *warcRecordOptions
	version      *WarcVersion
	headers      *WarcFields
	recordType   RecordType
	content      diskbuffer.Buffer
	headerSyntax []error
}

// Write implements the io.Writer interface
// Data written is added to the record's content block
func (rb *recordBuilder) Write(p []byte) (n int, err error) {
	return rb.content.Write(p)
}

// WriteString implements the io.StringWriter interface
// Data written is added to the record's content block
func (rb *recordBuilder) WriteString(s string) (n int, err error) {
	return rb.content.WriteString(s)
}

// ReadFrom implements the io.ReaderFrom interface
// Data written is added to the record's content block
func (rb *recordBuilder) ReadFrom(r io.Reader) (n int64, err error) {
	return rb.content.ReadFrom(r)
}

// AddWarcHeader adds a new WARC header field with the given name and a string value to the record
func (rb *recordBuilder) AddWarcHeader(name string, value string) {
	if rb.opts.errSyntax != ErrIgnore {
		if err := checkFieldSyntax(name, value, 0, OuterHeader); err != nil {
			rb.headerSyntax = append(rb.headerSyntax, err)
		}
	}
	rb.headers.Add(name, value)
}

// AddWarcHeaderInt adds a new WARC header field with the given name and an int value to the record
func (rb *recordBuilder) AddWarcHeaderInt(name string, value int) {
	rb.AddWarcHeader(name, strconv.Itoa(value))
}

// AddWarcHeaderInt64 adds a new WARC header field with the given name and an int64 value to the record
func (rb *recordBuilder) AddWarcHeaderInt64(name string, value int64) {
	rb.AddWarcHeader(name, strconv.FormatInt(value, 10))
}

// AddWarcHeaderTime adds a new WARC header field with the given name and a time.Time value to the record
func (rb *recordBuilder) AddWarcHeaderTime(name string, value time.Time) {
	if rb.version.id == V1_0.id {
		rb.AddWarcHeader(name, value.UTC().Format(time.RFC3339))
	} else {
		rb.AddWarcHeader(name, value.UTC().Format(time.RFC3339Nano))
	}
}

// Close releases resources used by the WarcRecordBuilder
// This method should only be used in the case when for some reason the record is not going to be build.
// Calling Build after Close is an error
func (rb *recordBuilder) Close() error {
	return rb.content.Close()
}

// Size returns the size of the record.
// It is legal to add more content after which the value returned from size will reflect the new size.
func (rb *recordBuilder) Size() int64 {
	return rb.content.Size()
}

// SetRecordType overrides the record type set in NewRecordBuilder
func (rb *recordBuilder) SetRecordType(recordType RecordType) {
	rb.recordType = recordType
	if recordType != 0 {
		rb.headers.Set(WarcType, recordType.String())
	}
}

func (rb *recordBuilder) Build() (WarcRecord, []error, error) {
	if !rb.ordered && !rb.headers.Has(WarcRecordID) {
		if id, err := rb.opts.recordIdFunc(); err != nil {
			if cerr := rb.Close(); cerr != nil {
				err = errors.Join(err, cerr)
			}
			return nil, nil, err
		} else {
			rb.headers.SetId(WarcRecordID, id)
		}
	}

	wr := &warcRecord{
		opts:       rb.opts,
		version:    rb.version,
		recordType: rb.recordType,
		headers:    rb.headers,
		closer: func() error {
			return rb.content.Close()
		},
	}

	validation, err := rb.validate(wr)
	if err != nil {
		if cerr := rb.Close(); cerr != nil {
			err = errors.Join(err, cerr)
		}
		return nil, validation, err
	}

	var blockValidation []error
	blockValidation, err = wr.parseBlock(rb.content)
	validation = append(validation, blockValidation...)
	if err != nil {
		if cerr := rb.Close(); cerr != nil {
			err = errors.Join(err, cerr)
		}
		return nil, validation, err
	}

	digestValidation, err := wr.ValidateDigest()
	validation = append(validation, digestValidation...)
	if err != nil {
		if cerr := rb.Close(); cerr != nil {
			err = errors.Join(err, cerr)
		}
		return nil, validation, err
	}

	return wr, validation, nil
}

func (rb *recordBuilder) validate(wr *warcRecord) ([]error, error) {
	if rb.opts.errSyntax == ErrFail && len(rb.headerSyntax) > 0 {
		return nil, rb.headerSyntax[0]
	}
	size := rb.content.Size()
	if (!rb.ordered || rb.opts.addMissingContentLength) && !wr.WarcHeader().Has(ContentLength) {
		wr.headers.SetInt64(ContentLength, size)
		if rb.ordered && rb.opts.reportRepairs {
			rb.headerSyntax = append(rb.headerSyntax, correction(RepairContentLength, missingHeaderField(ContentLength), ContentLength, "", wr.headers.Get(ContentLength)))
		}
	}

	rt, validation, err := validateHeader(rb.headers, wr.version, wr.opts)
	if rb.ordered && wr.recordType == 0 {
		wr.recordType = rt
	}
	return slices.Concat(rb.headerSyntax, validation), err
}

// NewRecordBuilder initializes a WarcRecordBuilder used for creating a new record.
//
// WarcRecordBuilder implements io.Writer for adding the content block. recordType might be 0, but then SetRecordType or
// AddWarcHeader(WarcType, "myRecordType") must be called before Build is called.
//
// When finished with adding headers and writing content, call Build on the WarcRecordBuilder to create a WarcRecord.
func NewRecordBuilder(recordType RecordType, opts ...WarcRecordOption) WarcRecordBuilder {
	return newRecordBuilder(recordType, opts...)
}

func newRecordBuilder(recordType RecordType, opts ...WarcRecordOption) *recordBuilder {
	o := newOptions(opts...)

	rb := &recordBuilder{
		opts:       o,
		version:    o.warcVersion,
		recordType: recordType,
		headers:    &WarcFields{},
		content:    diskbuffer.New(o.bufferOptions...),
	}
	if recordType != 0 {
		rb.headers.Set(WarcType, recordType.String())
	}
	return rb
}

// NewRecordBuilderFromHeader copies fields in source order and resolves the record
// type from WARC-Type. Missing IDs are generated only with WithAddMissingRecordId.
// Use WithVersion to specify the original version.
func NewRecordBuilderFromHeader(h *WarcFields, opts ...WarcRecordOption) WarcRecordBuilder {
	b := newRecordBuilder(0, opts...)
	b.ordered = true
	for _, field := range *h {
		b.AddWarcHeader(field.Name, field.Value)
	}
	return b
}
