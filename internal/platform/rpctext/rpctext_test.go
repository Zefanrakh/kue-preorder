package rpctext_test

import (
	"context"
	"testing"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/fieldmaskpb"
	"google.golang.org/protobuf/types/known/structpb"
	"google.golang.org/protobuf/types/known/wrapperspb"
	"pgregory.net/rapid"

	catalogv1 "github.com/Zefanrakh/kue-preorder/api/gen/go/kuepreorder/catalog/v1"
	mediav1 "github.com/Zefanrakh/kue-preorder/api/gen/go/kuepreorder/media/v1"
	"github.com/Zefanrakh/kue-preorder/internal/platform/rpctext"
)

func TestStripNUL(t *testing.T) {
	tests := map[string]struct{ in, want proto.Message }{
		"field": {
			&catalogv1.CreateProductRequest{Name: "Do\x00nut\x00", Slug: "donut", Description: "\x00", Active: true},
			&catalogv1.CreateProductRequest{Name: "Donut", Slug: "donut", Active: true},
		},
		"map keys and values": {
			&catalogv1.CreateVariantRequest{Options: map[string]string{"ra\x00sa": "cok\x00lat", "ukuran": "20x20\x00"}},
			&catalogv1.CreateVariantRequest{Options: map[string]string{"rasa": "coklat", "ukuran": "20x20"}},
		},
		"list": {
			&fieldmaskpb.FieldMask{Paths: []string{"a\x00", "b", "\x00c"}},
			&fieldmaskpb.FieldMask{Paths: []string{"a", "b", "c"}},
		},
		"nested messages, in maps, lists, and oneofs": {
			&structpb.Struct{Fields: map[string]*structpb.Value{"k\x00": structpb.NewListValue(&structpb.ListValue{Values: []*structpb.Value{
				structpb.NewStringValue("x\x00"), structpb.NewNumberValue(2),
			}})}},
			&structpb.Struct{Fields: map[string]*structpb.Value{"k": structpb.NewListValue(&structpb.ListValue{Values: []*structpb.Value{
				structpb.NewStringValue("x"), structpb.NewNumberValue(2),
			}})}},
		},
		"bytes stay": {
			&mediav1.UploadImageRequest{Content: []byte("\x00png\x00")},
			&mediav1.UploadImageRequest{Content: []byte("\x00png\x00")},
		},
		"text without NUL stays": {
			&catalogv1.CreateProductRequest{Name: "  Donut\n\tkeju é 🍩 "},
			&catalogv1.CreateProductRequest{Name: "  Donut\n\tkeju é 🍩 "},
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			rpctext.StripNUL(tt.in)
			if !proto.Equal(tt.in, tt.want) {
				t.Errorf("StripNUL() = %v, want %v", tt.in, tt.want)
			}
		})
	}
}

// Keys that become equal are one key, with the value of one of them.
func TestStripNUL_EqualKeys(t *testing.T) {
	m := &catalogv1.CreateVariantRequest{Options: map[string]string{"rasa": "keju", "ra\x00sa": "coklat"}}
	rpctext.StripNUL(m)
	if v := m.GetOptions()["rasa"]; len(m.GetOptions()) != 1 || (v != "keju" && v != "coklat") {
		t.Errorf("options = %q, want one rasa", m.GetOptions())
	}
}

// However many entries a map has, and however many of their keys change, none
// keeps a NUL and none is lost.
func TestStripNUL_Maps(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		want := rapid.MapOf(rapid.StringMatching(`[a-z]{1,8}`), rapid.StringMatching(`[a-z ]{0,8}`)).Draw(t, "options")
		in := &catalogv1.CreateVariantRequest{Options: map[string]string{}}
		for k, v := range want {
			if rapid.Bool().Draw(t, "dirty key") {
				k = k[:1] + "\x00" + k[1:]
			}
			if rapid.Bool().Draw(t, "dirty value") {
				v += "\x00"
			}
			in.Options[k] = v
		}
		rpctext.StripNUL(in)
		if !proto.Equal(in, &catalogv1.CreateVariantRequest{Options: want}) {
			t.Fatalf("options = %q, want %q", in.GetOptions(), want)
		}
	})
}

// The handler gets the clean message.
func TestInterceptor(t *testing.T) {
	var got string
	next := func(_ context.Context, req connect.AnyRequest) (connect.AnyResponse, error) {
		got = req.Any().(*wrapperspb.StringValue).GetValue()
		return connect.NewResponse(&wrapperspb.StringValue{}), nil
	}
	if _, err := rpctext.Interceptor().WrapUnary(next)(t.Context(), connect.NewRequest(wrapperspb.String("Sa\x00ri"))); err != nil {
		t.Fatal(err)
	}
	if got != "Sari" {
		t.Errorf("handler got %q, want Sari", got)
	}
}
