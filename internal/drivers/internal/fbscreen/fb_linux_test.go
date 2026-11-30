//go:build linux

package fbscreen

import (
	"runtime"
	"testing"
	"unsafe"
)

func TestLinuxFBStructSizes(t *testing.T) {
	if got := unsafe.Sizeof(fbVarScreenInfo{}); got != 160 {
		t.Fatalf("sizeof(fb_var_screeninfo) = %d, want 160", got)
	}
	switch runtime.GOARCH {
	case "arm64", "amd64", "riscv64", "loong64", "ppc64", "ppc64le", "mips64", "mips64le", "s390x":
		if got := unsafe.Sizeof(fbFixScreenInfo{}); got != 80 {
			t.Fatalf("sizeof(fb_fix_screeninfo) = %d, want 80 on 64-bit", got)
		}
	case "arm", "386", "mips", "mipsle":
		if got := unsafe.Sizeof(fbFixScreenInfo{}); got != 68 {
			t.Fatalf("sizeof(fb_fix_screeninfo) = %d, want 68 on 32-bit", got)
		}
	}
}
