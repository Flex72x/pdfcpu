/*
Copyright 2026 The pdfcpu Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

	http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package pdfcpu

import (
	"fmt"
	"maps"
	"slices"
	"strconv"

	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu/model"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu/types"
)

func appendPDFObject(ctx *model.Context, dst []byte, obj types.Object) ([]byte, error) {
	switch obj := obj.(type) {
	case nil:
		return append(dst, "null"...), nil
	case types.Dict:
		return appendPDFDict(ctx, dst, obj)
	case types.Array:
		return appendPDFArray(ctx, dst, obj)
	case types.IndirectRef:
		ref, ok := writtenReference(ctx, obj)
		if !ok {
			return append(dst, "null"...), nil
		}
		dst = strconv.AppendInt(dst, int64(ref.ObjectNumber), 10)
		dst = append(dst, ' ')
		dst = strconv.AppendInt(dst, int64(ref.GenerationNumber), 10)
		return append(dst, ' ', 'R'), nil
	case types.Name:
		return append(dst, obj.PDFString()...), nil
	case types.Integer:
		return strconv.AppendInt(dst, int64(obj), 10), nil
	case types.Float:
		return strconv.AppendFloat(dst, obj.Value(), 'f', 12, 64), nil
	case types.Boolean:
		return strconv.AppendBool(dst, obj.Value()), nil
	case types.StringLiteral:
		return append(dst, obj.PDFString()...), nil
	case types.HexLiteral:
		return append(dst, obj.PDFString()...), nil
	case types.LazyObjectStreamObject:
		return appendLazyObjectStreamObject(ctx, dst, obj)
	default:
		return nil, fmt.Errorf("unsupported PDF object type %T", obj)
	}
}

func appendLazyObjectStreamObject(ctx *model.Context, dst []byte, obj types.LazyObjectStreamObject) ([]byte, error) {
	if ctx.Write.Full != nil {
		o, err := obj.DecodedObject(ctx.Write.Full.Context)
		if err != nil {
			return nil, err
		}
		return appendPDFObject(ctx, dst, o)
	}
	data, err := obj.GetData()
	if err != nil {
		return nil, err
	}
	return append(dst, data...), nil
}

func appendPDFArray(ctx *model.Context, dst []byte, a types.Array) ([]byte, error) {
	dst = append(dst, '[')
	for i, obj := range a {
		if i > 0 && arrayObjectNeedsSpace(obj) {
			dst = append(dst, ' ')
		}
		var err error
		dst, err = appendPDFObject(ctx, dst, obj)
		if err != nil {
			return nil, err
		}
	}
	return append(dst, ']'), nil
}

func arrayObjectNeedsSpace(obj types.Object) bool {
	switch obj.(type) {
	case types.Dict, types.Array, types.Name:
		return false
	default:
		return true
	}
}

func appendPDFDict(ctx *model.Context, dst []byte, d types.Dict) ([]byte, error) {
	dst = append(dst, "<<"...)
	for _, key := range slices.Sorted(maps.Keys(d)) {
		var err error
		dst, err = appendPDFDictEntry(ctx, dst, key, d[key])
		if err != nil {
			return nil, err
		}
	}
	return append(dst, ">>"...), nil
}

func appendPDFDictEntry(ctx *model.Context, dst []byte, key string, obj types.Object) ([]byte, error) {
	dst = append(dst, '/')
	dst = append(dst, types.EncodeName(key)...)
	if dictObjectNeedsSpace(obj) {
		dst = append(dst, ' ')
	}
	return appendPDFObject(ctx, dst, obj)
}

func dictObjectNeedsSpace(obj types.Object) bool {
	switch obj.(type) {
	case types.Dict, types.Array, types.Name, types.StringLiteral, types.HexLiteral:
		return false
	default:
		return true
	}
}

// writePDFString keeps incremental output on the original serializer.
func writePDFString(ctx *model.Context, obj types.Object) (string, error) {
	if ctx.Write.Full == nil {
		return obj.PDFString(), nil
	}
	b, err := appendPDFObject(ctx, nil, obj)
	return string(b), err
}
