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
	"fmt"
	"math"
	"strconv"
	"strings"
	"testing"
)

func TestParseHeaderDecimal(t *testing.T) {
	for value, want := range map[string]int64{
		"0": 0, "08": 8, "9223372036854775807": math.MaxInt64,
	} {
		if got, err := parseHeaderDecimal(value); got != want || err != nil {
			t.Errorf("parseHeaderDecimal(%q) = %d, %v, want %d, nil", value, got, err, want)
		}
	}

	for _, value := range []string{"", "+1", "-1", " 1", "1 ", "1_0", "١", "92233720368547758080x"} {
		want := fmt.Sprintf("expected decimal digits, got %q", value)
		if got, err := parseHeaderDecimal(value); got != 0 || err == nil || err.Error() != want {
			t.Errorf("parseHeaderDecimal(%q) = %d, %v, want 0, %q", value, got, err, want)
		}
	}

	const overflow = "9223372036854775808"
	got, err := parseHeaderDecimal(overflow)
	var numErr *strconv.NumError
	if got != math.MaxInt64 || !errors.Is(err, strconv.ErrRange) || !errors.As(err, &numErr) ||
		numErr.Func != "ParseInt" || numErr.Num != overflow {
		t.Errorf("parseHeaderDecimal(%q) = %d, %v, want MaxInt64 and the ParseInt range error", overflow, got, err)
	}
}

func TestValidateHeader(t *testing.T) {
	tests := []struct {
		name              string
		header            *WarcFields
		opts              *warcRecordOptions
		wantErr           error
		wantValidationErr error
	}{
		{
			"Valid warcinfo header",
			&WarcFields{
				&nameValue{Name: WarcDate, Value: "2017-03-06T04:03:53Z"},
				&nameValue{Name: WarcRecordID, Value: "<urn:uuid:e9a0cecc-0221-11e7-adb1-0242ac120008>"},
				&nameValue{Name: WarcFilename, Value: "temp-20170306040353.warc.gz"},
				&nameValue{Name: WarcType, Value: "warcinfo"},
				&nameValue{Name: ContentType, Value: "application/warc-fields"},
				&nameValue{Name: ContentLength, Value: "249"},
			},
			newOptions(),
			nil,
			nil,
		},

		{
			"Missing required field: Warc-Type",
			&WarcFields{
				&nameValue{Name: WarcDate, Value: "2017-13-06T04:03:53Z"},
				&nameValue{Name: WarcRecordID, Value: "<urn:uuid:e9a0cecc-0221-11e7-adb1-0242ac120008>"},
				&nameValue{Name: WarcFilename, Value: "temp-20170306040353.warc.gz"},
				&nameValue{Name: ContentType, Value: "application/warc-fields"},
				&nameValue{Name: ContentLength, Value: "249"},
			},
			newOptions(WithSpecViolationPolicy(ErrFail)),
			fmt.Errorf("missing required field %s", WarcType),
			nil,
		},
		{
			"Month out of range",
			&WarcFields{
				&nameValue{Name: WarcDate, Value: "2017-13-06T04:03:53Z"},
				&nameValue{Name: WarcRecordID, Value: "<urn:uuid:e9a0cecc-0221-11e7-adb1-0242ac120008>"},
				&nameValue{Name: WarcType, Value: "resource"},
				&nameValue{Name: ContentLength, Value: "249"},
			},
			newOptions(WithSpecViolationPolicy(ErrFail)),
			errors.New("gowarc: parsing time \"2017-13-06T04:03:53Z\": month out of range at header WARC-Date"),
			nil,
		},
		{
			"Missing recommended field: Content-Type",
			&WarcFields{
				&nameValue{Name: WarcTargetURI, Value: "https://example.org/"},
				&nameValue{Name: WarcDate, Value: "2017-12-06T04:03:53Z"},
				&nameValue{Name: WarcRecordID, Value: "<urn:uuid:e9a0cecc-0221-11e7-adb1-0242ac120008>"},
				&nameValue{Name: WarcType, Value: "resource"},
				&nameValue{Name: ContentLength, Value: "249"},
			},
			newOptions(WithSpecViolationPolicy(ErrFail)),
			nil,
			newHeaderFieldError("", "missing recommended field: Content-Type"),
		},
		{
			"Illegal field 'Warc-Filename' in resource record",
			&WarcFields{
				&nameValue{Name: WarcTargetURI, Value: "https://example.org/"},
				&nameValue{Name: WarcDate, Value: "2017-12-06T04:03:53Z"},
				&nameValue{Name: WarcRecordID, Value: "<urn:uuid:e9a0cecc-0221-11e7-adb1-0242ac120008>"},
				&nameValue{Name: WarcFilename, Value: "temp-20170306040353.warc.gz"},
				&nameValue{Name: WarcType, Value: "resource"},
				&nameValue{Name: ContentLength, Value: "249"},
				&nameValue{Name: ContentType, Value: "application/http; msgtype=response"},
			},
			newOptions(),
			nil,
			errors.New("gowarc: illegal field 'WARC-Filename' in record type 'resource' at header WARC-Filename"),
		},
		{
			"Browsertrix extension fields",
			&WarcFields{
				&nameValue{Name: WarcDate, Value: "2024-03-17T16:26:51.802Z"},
				&nameValue{Name: WarcRecordID, Value: "<urn:uuid:d3aae465-714f-4aa8-8f1b-23e75b09af42>"},
				&nameValue{Name: WarcType, Value: "response"},
				&nameValue{Name: ContentType, Value: "application/http; msgtype=response"},
				&nameValue{Name: ContentLength, Value: "249"},
				&nameValue{Name: WarcTargetURI, Value: "http://www.example.com/"},
				&nameValue{Name: WarcPayloadDigest, Value: "sha256:e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"},
				&nameValue{Name: WarcPageID, Value: "53b8df8a-3b50-42bc-8c01-747e94fcd2bc"},
				&nameValue{Name: WarcResourceType, Value: "document"},
				&nameValue{Name: WarcJSONMetadata, Value: "{\"ipType\":\"Public\",\"cert\":{\"issuer\":\"GeoTrust RSA CA 2018\",\"ctc\":\"1\"}}"},
			},
			newOptions(WithSpecViolationPolicy(ErrFail)),
			nil,
			nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rt, validation, err := validateHeader(tt.header, V1_1, tt.opts)
			if err != nil && tt.wantErr == nil {
				t.Errorf("validateHeader() unexpected error = %v", err)
				return
			}
			if err == nil && tt.wantErr != nil {
				t.Errorf("validateHeader() expected error = %v, got nil", tt.wantErr)
				return
			}
			if err != nil && tt.wantErr != nil && err.Error() != tt.wantErr.Error() {
				t.Errorf("validateHeader() error = %v, want %v", err.Error(), tt.wantErr.Error())
				return
			}
			if rt != stringToRecordType(tt.header.Get(WarcType)) {
				t.Errorf("validateHeader() rt = %v, want %v", rt, tt.header.Get(WarcType))
			}
			if tt.wantValidationErr == nil && len(validation) > 0 {
				t.Errorf("validateHeader() unexpected validation error = %v", validation)
				return
			}
			if tt.wantValidationErr != nil {
				if len(validation) != 1 {
					t.Errorf("validateHeader() want single validation error = %v, got %v", tt.wantValidationErr, validation)
					return
				}
				err := validation[0]
				if err.Error() != tt.wantValidationErr.Error() {
					t.Errorf("validateHeader() got validation error = %v, want error %v", err.Error(), tt.wantValidationErr.Error())
				}
			}
		})
	}
}

func TestValidateHeaderMissingTargetURI(t *testing.T) {
	for _, rt := range []RecordType{Response, Resource, Request, Revisit, Conversion, Continuation, Metadata, Warcinfo} {
		t.Run(rt.String(), func(t *testing.T) {
			header := &WarcFields{
				{Name: WarcType, Value: rt.String()},
				{Name: WarcDate, Value: "2017-03-06T04:03:53Z"},
				{Name: WarcRecordID, Value: "<urn:uuid:e9a0cecc-0221-11e7-adb1-0242ac120008>"},
				{Name: ContentLength, Value: "0"},
			}
			_, warnings, err := validateHeader(header, V1_1, newOptions(WithStrictValidation()))
			if rt == Metadata || rt == Warcinfo {
				if err != nil || len(warnings) != 0 {
					t.Fatalf("unexpected warnings %v or error %v", warnings, err)
				}
			} else if err == nil || !strings.Contains(err.Error(), "missing required field: WARC-Target-URI") {
				t.Fatalf("expected a missing WARC-Target-URI error, got %v", err)
			}
		})
	}
}

func TestNormalizeName(t *testing.T) {
	type test struct {
		name string
		want string
	}
	var tests []test

	// Add all known headers as test cases
	for fieldName, def := range lcHdrNameToDef {
		tests = append(tests, test{fieldName, def.name})
	}

	tests = append(tests,
		test{
			// Test that unknown headers are normalized to title case
			name: "WARC-SOME-UNKNOWN-HEADER",
			want: "Warc-Some-Unknown-Header",
		},
	)

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, _ := normalizeName(tt.name)
			if got != tt.want {
				t.Errorf("normalizeName() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestValidateHeader_DuplicateField_ErrFail(t *testing.T) {
	header := &WarcFields{
		&nameValue{Name: WarcDate, Value: "2017-03-06T04:03:53Z"},
		&nameValue{Name: WarcRecordID, Value: "<urn:uuid:e9a0cecc-0221-11e7-adb1-0242ac120008>"},
		&nameValue{Name: WarcType, Value: "warcinfo"},
		&nameValue{Name: ContentLength, Value: "0"},
		&nameValue{Name: ContentType, Value: "application/warc-fields"},
		&nameValue{Name: WarcDate, Value: "2017-04-06T04:03:53Z"}, // duplicate!
	}
	opts := newOptions(WithSpecViolationPolicy(ErrFail))
	_, _, err := validateHeader(header, V1_1, opts)
	if err == nil {
		t.Fatalf("err: expected an error")
	}
	if got, want := err.Error(), "field occurs more than once"; !strings.Contains(got, want) {
		t.Errorf("err.Error() = %v, want to contain %v", got, want)
	}
}

func TestValidateHeader_DuplicateField_ErrWarn(t *testing.T) {
	header := &WarcFields{
		&nameValue{Name: WarcDate, Value: "2017-03-06T04:03:53Z"},
		&nameValue{Name: WarcRecordID, Value: "<urn:uuid:e9a0cecc-0221-11e7-adb1-0242ac120008>"},
		&nameValue{Name: WarcType, Value: "warcinfo"},
		&nameValue{Name: ContentLength, Value: "0"},
		&nameValue{Name: ContentType, Value: "application/warc-fields"},
		&nameValue{Name: WarcDate, Value: "2017-04-06T04:03:53Z"},
	}
	opts := newOptions(WithSpecViolationPolicy(ErrWarn))
	_, validation, err := validateHeader(header, V1_1, opts)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got := validation; len(got) == 0 {
		t.Errorf("validation = %v, want nonempty", got)
	}
	if got, want := fmt.Sprint(validation), "field occurs more than once"; !strings.Contains(got, want) {
		t.Errorf("fmt.Sprint(validation) = %v, want to contain %v", got, want)
	}
}

func TestValidateHeader_IllegalConcurrentTo_Warcinfo_ErrFail(t *testing.T) {
	header := &WarcFields{
		&nameValue{Name: WarcDate, Value: "2017-03-06T04:03:53Z"},
		&nameValue{Name: WarcRecordID, Value: "<urn:uuid:e9a0cecc-0221-11e7-adb1-0242ac120008>"},
		&nameValue{Name: WarcType, Value: "warcinfo"},
		&nameValue{Name: ContentLength, Value: "0"},
		&nameValue{Name: ContentType, Value: "application/warc-fields"},
		&nameValue{Name: WarcConcurrentTo, Value: "<urn:uuid:fff0cecc-0221-11e7-adb1-0242ac120008>"},
	}
	opts := newOptions(WithSpecViolationPolicy(ErrFail))
	_, _, err := validateHeader(header, V1_1, opts)
	if err == nil {
		t.Fatalf("err: expected an error")
	}
	if got, want := err.Error(), "illegal field"; !strings.Contains(got, want) {
		t.Errorf("err.Error() = %v, want to contain %v", got, want)
	}
}

func TestValidateHeader_IllegalConcurrentTo_Warcinfo_ErrWarn(t *testing.T) {
	header := &WarcFields{
		&nameValue{Name: WarcDate, Value: "2017-03-06T04:03:53Z"},
		&nameValue{Name: WarcRecordID, Value: "<urn:uuid:e9a0cecc-0221-11e7-adb1-0242ac120008>"},
		&nameValue{Name: WarcType, Value: "warcinfo"},
		&nameValue{Name: ContentLength, Value: "0"},
		&nameValue{Name: ContentType, Value: "application/warc-fields"},
		&nameValue{Name: WarcConcurrentTo, Value: "<urn:uuid:fff0cecc-0221-11e7-adb1-0242ac120008>"},
	}
	opts := newOptions(WithSpecViolationPolicy(ErrWarn))
	_, validation, err := validateHeader(header, V1_1, opts)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got := validation; len(got) == 0 {
		t.Errorf("validation = %v, want nonempty", got)
	}
}

func TestValidateHeader_MissingRequiredField_ErrWarn(t *testing.T) {
	header := &WarcFields{
		&nameValue{Name: WarcType, Value: "warcinfo"},
		&nameValue{Name: ContentLength, Value: "0"},
	}
	opts := newOptions(WithSpecViolationPolicy(ErrWarn))
	_, validation, err := validateHeader(header, V1_1, opts)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got := validation; len(got) == 0 {
		t.Errorf("validation = %v, want nonempty", got)
	}
	if got, want := fmt.Sprint(validation), "missing required field"; !strings.Contains(got, want) {
		t.Errorf("fmt.Sprint(validation) = %v, want to contain %v", got, want)
	}
}

func TestValidateHeader_MissingContentType_ErrWarn(t *testing.T) {
	header := &WarcFields{
		&nameValue{Name: WarcTargetURI, Value: "https://example.org/"},
		&nameValue{Name: WarcDate, Value: "2017-03-06T04:03:53Z"},
		&nameValue{Name: WarcRecordID, Value: "<urn:uuid:e9a0cecc-0221-11e7-adb1-0242ac120008>"},
		&nameValue{Name: WarcType, Value: "resource"},
		&nameValue{Name: ContentLength, Value: "249"},
	}
	opts := newOptions(WithSpecViolationPolicy(ErrWarn))
	_, validation, err := validateHeader(header, V1_1, opts)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got := validation; len(got) == 0 {
		t.Errorf("validation = %v, want nonempty", got)
	}
	if got, want := fmt.Sprint(validation), "missing recommended field: Content-Type"; !strings.Contains(got, want) {
		t.Errorf("fmt.Sprint(validation) = %v, want to contain %v", got, want)
	}
}

func TestResolveRecordType_UnknownType_ErrWarn(t *testing.T) {
	header := &WarcFields{
		&nameValue{Name: WarcType, Value: "unknowntype"},
	}
	opts := newOptions(WithUnknownRecordTypePolicy(ErrWarn))
	rt, validation, err := resolveRecordType(header, opts)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got, want := rt, RecordType(0); got != want {
		t.Errorf("rt = %#v, want %#v", got, want)
	}
	if got := validation; len(got) == 0 {
		t.Errorf("validation = %v, want nonempty", got)
	}
}

func TestResolveRecordType_UnknownType_ErrFail(t *testing.T) {
	header := &WarcFields{
		&nameValue{Name: WarcType, Value: "unknowntype"},
	}
	opts := newOptions(WithUnknownRecordTypePolicy(ErrFail))
	_, _, err := resolveRecordType(header, opts)
	if err == nil {
		t.Fatalf("err: expected an error")
	}
	if got, want := err.Error(), "unrecognized value"; !strings.Contains(got, want) {
		t.Errorf("err.Error() = %v, want to contain %v", got, want)
	}
}

func TestResolveRecordType_MissingType_ErrWarn(t *testing.T) {
	header := &WarcFields{
		&nameValue{Name: WarcDate, Value: "2017-03-06T04:03:53Z"},
	}
	opts := newOptions(WithSpecViolationPolicy(ErrWarn))
	_, validation, err := resolveRecordType(header, opts)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got := validation; len(got) == 0 {
		t.Errorf("validation = %v, want nonempty", got)
	}
}

func TestResolveRecordType_MissingType_ErrIgnore(t *testing.T) {
	header := &WarcFields{
		&nameValue{Name: WarcDate, Value: "2017-03-06T04:03:53Z"},
	}
	opts := newOptions(WithSpecViolationPolicy(ErrIgnore), WithUnknownRecordTypePolicy(ErrIgnore))
	rt, validation, err := resolveRecordType(header, opts)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got, want := rt, RecordType(0); got != want {
		t.Errorf("rt = %#v, want %#v", got, want)
	}
	if got := validation; len(got) != 0 {
		t.Errorf("validation = %v, want empty", got)
	}
}

func TestCheckLegal_UnknownRecordType(t *testing.T) {
	opts := newOptions(WithSpecViolationPolicy(ErrFail))
	shouldValidate, err := checkLegal(opts, WarcDate, V1_1, 0, lcHdrNameToDef["warc-date"])
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got := shouldValidate; got {
		t.Errorf("shouldValidate = %v, want false", got)
	} // unknown record types skip validation
}

func TestCheckLegal_FieldNotInSpec(t *testing.T) {
	opts := newOptions(WithSpecViolationPolicy(ErrFail))
	// WarcRefersToDate is only in V1_1 not V1_0
	def := lcHdrNameToDef["warc-refers-to-date"]
	shouldValidate, err := checkLegal(opts, WarcRefersToDate, V1_0, Revisit, def)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got := shouldValidate; got {
		t.Errorf("shouldValidate = %v, want false", got)
	}
}

func TestDuplicateValidationOrder(t *testing.T) {
	header := specTestHeader(Response)
	header.Set(ContentLength, "bad")
	header.Add("cOnTeNt-LeNgTh", "0")
	header.Add(WarcConcurrentTo, "<urn:example:a>")
	header.Add(WarcConcurrentTo, "<urn:example:b>")
	header.Add("X-Extension", "1")
	header.Add("x-extension", "2")
	valueErr := newHeaderFieldError(ContentLength, "expected decimal digits, got \"bad\"")
	duplicate := newHeaderFieldError(ContentLength, "field occurs more than once")
	_, warnings, err := validateHeader(header, V1_1, newOptions(WithSpecViolationPolicy(ErrWarn)))
	if err != nil || !equalValidation(warnings, []error{valueErr, duplicate, duplicate}) {
		t.Fatalf("warnings %v, error %v", warnings, err)
	}
	_, warnings, err = validateHeader(header, V1_1, newOptions(WithSpecViolationPolicy(ErrFail)))
	if len(warnings) != 0 || !equalValidation([]error{err}, []error{valueErr}) {
		t.Fatalf("strict warnings %v, error %v", warnings, err)
	}
}
