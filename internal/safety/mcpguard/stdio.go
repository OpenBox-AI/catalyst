package mcpguard

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"time"
)

const shutdownGrace = 3 * time.Second

// Run starts one explicitly configured child, relays MCP over its stdio and
// waits for it to exit. The child inherits the working directory and
// environment. Neither its arguments nor its protocol bytes are logged here.
func Run(ctx context.Context, command []string, input io.Reader, output, stderr io.Writer, decide Decide) error {
	if len(command) == 0 || command[0] == "" || decide == nil {
		return errors.New("MCP stdio wrapper requires a server command and evaluator")
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	child := exec.CommandContext(ctx, command[0], command[1:]...)
	child.WaitDelay = shutdownGrace
	childIn, err := child.StdinPipe()
	if err != nil {
		return err
	}
	defer childIn.Close()

	// Wait may run alongside relay. Own both ends of this pipe so Wait
	// cannot close the read end before buffered responses are delivered.
	childOut, childWriter, err := os.Pipe()
	if err != nil {
		return err
	}
	defer childOut.Close()
	child.Stdout, child.Stderr = childWriter, stderr
	err = child.Start()
	_ = childWriter.Close()
	if err != nil {
		return err
	}

	p := &proxy{context: ctx, decide: decide, client: output, server: childIn, calls: make(map[string]string)}
	waitDone, inputDone, outputDone := make(chan error, 1), make(chan error, 1), make(chan error, 1)
	go func() { waitDone <- child.Wait() }()
	go func() {
		err := relay(input, p.fromClient)
		_ = childIn.Close()
		inputDone <- err
	}()
	go func() { outputDone <- relay(childOut, p.fromServer) }()

	// Either endpoint can close first. Drain output from a cooperative
	// child, but bound exit if the child retains its pipe after disconnect.
	var timeout <-chan time.Time
	var waitErr error
	for waitDone != nil || outputDone != nil {
		select {
		case err := <-inputDone:
			if err != nil {
				cancel()
				if waitDone != nil {
					<-waitDone
				}
				return err
			}
			inputDone = nil
		case err := <-outputDone:
			if err != nil {
				cancel()
				if waitDone != nil {
					<-waitDone
				}
				return err
			}
			_ = childIn.Close()
			outputDone = nil
		case waitErr = <-waitDone:
			waitDone = nil
		case <-timeout:
			cancel()
			if waitDone != nil {
				<-waitDone
			}
			return errors.New("MCP server did not finish shutting down")
		case <-ctx.Done():
			if waitDone != nil {
				<-waitDone
			}
			return ctx.Err()
		}
		if timeout == nil {
			timeout = time.After(shutdownGrace)
		}
	}
	return waitErr
}
