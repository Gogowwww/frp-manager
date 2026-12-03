package main

import (
	"reflect"
	"testing"
)

func TestMultipathTCPEnv(t *testing.T) {
	cases := []struct {
		name string
		in   []string
		want []string
	}{
		{"absent", []string{"PATH=/bin"}, []string{"PATH=/bin", "GODEBUG=multipathtcp=0"}},
		{"autre réglage", []string{"GODEBUG=http2debug=1"}, []string{"GODEBUG=http2debug=1,multipathtcp=0"}},
		{"déjà zéro", []string{"GODEBUG=multipathtcp=0"}, []string{"GODEBUG=multipathtcp=0"}},
		{"remplace deux", []string{"GODEBUG=multipathtcp=2,http2debug=1"}, []string{"GODEBUG=multipathtcp=0,http2debug=1"}},
		{"deux entrées", []string{"GODEBUG=multipathtcp=2", "GODEBUG=netdns=go"}, []string{"GODEBUG=multipathtcp=0", "GODEBUG=netdns=go,multipathtcp=0"}},
	}
	for _, tc := range cases {
		if got := multipathTCPEnv(tc.in); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s : %v, attendu %v", tc.name, got, tc.want)
		}
	}
}

func TestPanelListener(t *testing.T) {
	ln, err := panelListener("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ln.Close()
}
