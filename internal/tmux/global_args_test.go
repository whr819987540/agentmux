package tmux

import (
	"reflect"
	"testing"
)

func TestGlobalArgs(t *testing.T) {
	for _, tc := range []struct {
		socket string
		want   []string
	}{
		{"", []string{"-u"}},
		{"work", []string{"-u", "-L", "work"}},
		{"/tmp/tmux-1000/work", []string{"-u", "-S", "/tmp/tmux-1000/work"}},
		{"./work", []string{"-u", "-S", "./work"}},
	} {
		if got := GlobalArgs(tc.socket); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("GlobalArgs(%q) = %v, want %v", tc.socket, got, tc.want)
		}
	}
}
