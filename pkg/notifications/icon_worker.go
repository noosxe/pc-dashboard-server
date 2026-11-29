package notifications

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image/png"
	"io"
	"os"
	"os/exec"
	"runtime"
	"runtime/debug"
	"time"
)

// SVG documents come from arbitrary senders, and the renderer can be driven into
// unbounded recursion (a fatal error that recover cannot catch) or into running
// practically forever. It therefore runs in a child process, the daemon's own
// binary, so that a crash or a hang costs only that icon.

const (
	svgTimeout      = 2 * time.Second
	svgWorkerMemory = 256 << 20
	svgWorkerStack  = 32 << 20
	// svgWorkerEnv marks a child, which must never start another one.
	svgWorkerEnv = "PC_DASHBOARD_SVG_WORKER"
)

// SVGWorkerArgs is the command line under which the binary has to call RunSVGWorker.
var SVGWorkerArgs = []string{"internal", "render-svg"}

// RunSVGWorker reads an SVG document and writes it as a PNG. It limits the
// process's own stack, memory and run time, and so is meant for a child process.
func RunSVGWorker(in io.Reader, out io.Writer) error {
	debug.SetMaxStack(svgWorkerStack)

	// The parent enforces the timeout; this one covers a parent that is gone.
	deadline := time.AfterFunc(2*svgTimeout, func() { os.Exit(3) })
	defer deadline.Stop()

	done := make(chan struct{})
	defer close(done)
	go func() {
		ticker := time.NewTicker(20 * time.Millisecond)
		defer ticker.Stop()
		var stats runtime.MemStats
		for {
			select {
			case <-done:
				return
			case <-ticker.C:
				if runtime.ReadMemStats(&stats); stats.HeapAlloc > svgWorkerMemory {
					os.Exit(3)
				}
			}
		}
	}()

	data, err := io.ReadAll(io.LimitReader(in, maxSVGBytes+1))
	if err != nil {
		return err
	}
	img, err := rasterizeSVG(data)
	if err != nil {
		return err
	}
	return png.Encode(out, img)
}

// limitedBuffer fails once more than max bytes have been written to it.
type limitedBuffer struct {
	bytes.Buffer
	max int
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if b.Len()+len(p) > b.max {
		return 0, errors.New("output exceeds the size limit")
	}
	return b.Buffer.Write(p)
}

// ReadFrom would otherwise be promoted from bytes.Buffer and bypass the limit.
func (b *limitedBuffer) ReadFrom(r io.Reader) (int64, error) {
	return io.Copy(struct{ io.Writer }{b}, r)
}

// renderSVG renders an SVG to PNG in a child process.
func renderSVG(data []byte) ([]byte, error) {
	if len(data) > maxSVGBytes {
		return nil, errors.New("SVG exceeds the input size limit")
	}
	if os.Getenv(svgWorkerEnv) != "" {
		return nil, errors.New("refusing to start an SVG renderer from within one")
	}
	executable, err := os.Executable()
	if err != nil {
		return nil, err
	}

	ctx, cancel := context.WithTimeout(context.Background(), svgTimeout)
	defer cancel()

	output := &limitedBuffer{max: maxPayloadBytes}
	cmd := exec.CommandContext(ctx, executable, SVGWorkerArgs...)
	cmd.Env = append(os.Environ(), svgWorkerEnv+"=1")
	cmd.Stdin = bytes.NewReader(data)
	cmd.Stdout = output // stderr is discarded: crash traces are long and expected
	cmd.WaitDelay = time.Second

	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return nil, errors.New("SVG rendering timed out")
		}
		return nil, fmt.Errorf("SVG rendering failed: %w", err)
	}

	config, err := png.DecodeConfig(bytes.NewReader(output.Bytes()))
	if err != nil || config.Width > targetIconSize || config.Height > targetIconSize {
		return nil, errors.New("SVG renderer returned an unexpected result")
	}
	return output.Bytes(), nil
}
