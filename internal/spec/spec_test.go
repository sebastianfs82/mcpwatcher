package spec

import "testing"

func TestMarkerRoundTrip(t *testing.T) {
	for _, desc := range []string{"", "Photos", "Has [brackets] inside"} {
		stored := WithMarker(desc, SourceFile)
		got, src, ok := ParseMarker(stored)
		if !ok || got != desc || src != SourceFile {
			t.Errorf("%q -> %q -> (%q, %q, %v)", desc, stored, got, src, ok)
		}
	}
	if _, _, ok := ParseMarker("Managed by Terraform"); ok {
		t.Error("unmarked description must not be managed")
	}
}

func TestNormalizeType(t *testing.T) {
	for in, want := range map[string]string{
		"": TypeStreamableHTTP, "http": TypeStreamableHTTP, "streamable-http": TypeStreamableHTTP,
		"STREAMABLE_HTTP": TypeStreamableHTTP, "streamableHttp": TypeStreamableHTTP, "sse": TypeSSE, "stdio": TypeStdio,
	} {
		if got, err := NormalizeType(in); err != nil || got != want {
			t.Errorf("%q -> %q, %v", in, got, err)
		}
	}
	if _, err := NormalizeType("grpc"); err == nil {
		t.Error("expected error")
	}
}

func TestSplitList(t *testing.T) {
	got := SplitList(" home, ,lab,home ")
	if len(got) != 2 || got[0] != "home" || got[1] != "lab" {
		t.Errorf("got %q", got)
	}
}
