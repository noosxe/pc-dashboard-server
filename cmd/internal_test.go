package cmd

import (
	"bytes"
	"image/png"
	"strings"
	"testing"

	"github.com/noosxe/pc-dashboard-server/pkg/notifications"
)

func TestRenderSVGCommand(t *testing.T) {
	found, rest, err := RootCmd.Find(notifications.SVGWorkerArgs)
	if err != nil || found != renderSVGCmd || len(rest) != 0 {
		t.Fatalf("worker arguments resolve to %v %v %v", found.Name(), rest, err)
	}
	if !internalCmd.Hidden {
		t.Error("the internal command should be hidden from help")
	}

	var out bytes.Buffer
	renderSVGCmd.SetIn(strings.NewReader(`<svg xmlns="http://www.w3.org/2000/svg" width="8" height="8"><rect width="8" height="8"/></svg>`))
	renderSVGCmd.SetOut(&out)
	defer renderSVGCmd.SetIn(nil)
	defer renderSVGCmd.SetOut(nil)
	if err := renderSVGCmd.RunE(renderSVGCmd, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := png.Decode(&out); err != nil {
		t.Errorf("output is not a PNG: %v", err)
	}
}
