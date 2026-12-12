package pty

import (
	"reflect"
	"testing"
)

func TestBuildAttachArgs_SharedAndDetach(t *testing.T) {
	shared := BuildAttachArgs("", "$12", false)
	wantShared := []string{"attach-session", "-t", "=$12"}
	if !reflect.DeepEqual(shared, wantShared) {
		t.Fatalf("shared args = %v, want %v", shared, wantShared)
	}

	sharedSock := BuildAttachArgs("custom", "$12", false)
	wantSharedSock := []string{"-L", "custom", "attach-session", "-t", "=$12"}
	if !reflect.DeepEqual(sharedSock, wantSharedSock) {
		t.Fatalf("shared socket args = %v, want %v", sharedSock, wantSharedSock)
	}

	detach := BuildAttachArgs("", "$12", true)
	wantDetach := []string{"attach-session", "-d", "-t", "=$12"}
	if !reflect.DeepEqual(detach, wantDetach) {
		t.Fatalf("detach args = %v, want %v", detach, wantDetach)
	}
}
