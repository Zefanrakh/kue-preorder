// Package rpctext drops the one character Postgres text cannot hold from
// every request (docs/architecture.md §7). A protobuf string may carry NUL
// (U+0000), for example pasted into a form; saving it fails with SQLSTATE
// 22021, which would reach the client as an internal error and alert us.
// Nobody types NUL on purpose, so it is dropped, not refused.
//
// Unary calls only: the contract has no streaming procedure, and one would
// need its own wrapping here.
package rpctext

import (
	"context"
	"strings"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

const nul = "\x00"

// Interceptor strips every request message before its handler sees it, so no
// module has to, and a new text field is covered from the start.
func Interceptor() connect.Interceptor {
	return connect.UnaryInterceptorFunc(func(next connect.UnaryFunc) connect.UnaryFunc {
		return func(ctx context.Context, req connect.AnyRequest) (connect.AnyResponse, error) {
			if m, ok := req.Any().(proto.Message); ok && !req.Spec().IsClient {
				StripNUL(m)
			}
			return next(ctx, req)
		}
	})
}

// StripNUL drops NUL from every string in m, at any depth: fields, lists, and
// the keys and values of maps. Bytes, such as a photo, stay as they are. Map
// keys that become equal keep one of their values.
func StripNUL(m proto.Message) {
	stripMessage(m.ProtoReflect())
}

func stripMessage(m protoreflect.Message) {
	m.Range(func(fd protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		switch {
		case fd.IsMap():
			stripMap(fd, v.Map())
		case fd.IsList():
			stripList(fd, v.List())
		case fd.Message() != nil:
			stripMessage(v.Message())
		case hasNUL(fd, v):
			m.Set(fd, stripped(v))
		}
		return true
	})
}

func stripList(fd protoreflect.FieldDescriptor, l protoreflect.List) {
	for i := range l.Len() {
		switch v := l.Get(i); {
		case fd.Message() != nil:
			stripMessage(v.Message())
		case hasNUL(fd, v):
			l.Set(i, stripped(v))
		}
	}
}

func stripMap(fd protoreflect.FieldDescriptor, m protoreflect.Map) {
	// A map may not grow while Range walks it: renamed keys are set after.
	renamed := map[string]protoreflect.Value{}
	m.Range(func(k protoreflect.MapKey, v protoreflect.Value) bool {
		switch value := fd.MapValue(); {
		case value.Message() != nil:
			stripMessage(v.Message())
		case hasNUL(value, v):
			v = stripped(v)
			m.Set(k, v)
		}
		if hasNUL(fd.MapKey(), k.Value()) {
			renamed[stripped(k.Value()).String()] = v
			m.Clear(k)
		}
		return true
	})
	for k, v := range renamed {
		m.Set(protoreflect.ValueOfString(k).MapKey(), v)
	}
}

// hasNUL reports whether v, a value of fd, is a string that holds NUL.
func hasNUL(fd protoreflect.FieldDescriptor, v protoreflect.Value) bool {
	return fd.Kind() == protoreflect.StringKind && strings.Contains(v.String(), nul)
}

func stripped(v protoreflect.Value) protoreflect.Value {
	return protoreflect.ValueOfString(strings.ReplaceAll(v.String(), nul, ""))
}
