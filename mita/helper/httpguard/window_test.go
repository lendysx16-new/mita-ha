package httpguard

import (
	"strconv"
	"testing"
	"time"
)

func TestWindow(t *testing.T) {
	var w Window
	if !w.Allow("host", 1, true) || w.Allow("host", 1, false) {
		t.Fatal("limit not enforced")
	}
	for i := 1; i < 4096; i++ {
		w.Allow(strconv.Itoa(i), 1, true)
	}
	if w.Allow("overflow", 1, true) {
		t.Fatal("unbounded state")
	}
	w.until = time.Now()
	if !w.Allow("overflow", 1, true) || len(w.hits) != 1 {
		t.Fatal("expired state retained")
	}
}
