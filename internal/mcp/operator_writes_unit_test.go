package mcp

import "testing"

func TestWriteAuthor(t *testing.T) {
	for _, tc := range []struct {
		name string
		p    principal
		want string
	}{
		{"access", principal{Actor: "operator:x", Channel: ChannelChatGPT, Access: true, Service: "dots"}, "dots"},
		{"bearer", principal{Actor: "client-x", Channel: ChannelBearer}, "client-x"},
		{"duet", principal{Actor: "operator:x", Channel: ChannelChatGPT, Access: true, Service: "duet"}, "duet"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := writeAuthor(tc.p); got != tc.want {
				t.Fatalf("writeAuthor = %q, want %q", got, tc.want)
			}
		})
	}
}
