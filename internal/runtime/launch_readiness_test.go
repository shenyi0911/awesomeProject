package runtime

import (
	"os/exec"
	"testing"
)

func TestMarkHealthyIfRunning(t *testing.T) {
	t.Run("marks current process healthy", func(t *testing.T) {
		inst := &AlgoInstance{cmd: &exec.Cmd{}}
		if !markHealthyIfRunning(inst) {
			t.Fatal("expected a running instance to become healthy")
		}
		if !inst.healthy.Load() {
			t.Fatal("healthy flag was not set")
		}
	})

	t.Run("does not resurrect an exited process", func(t *testing.T) {
		inst := &AlgoInstance{}
		if markHealthyIfRunning(inst) {
			t.Fatal("expected an instance without a process to remain unhealthy")
		}
		if inst.healthy.Load() {
			t.Fatal("healthy flag must remain false")
		}
	})

	t.Run("does not resurrect a reclaimed process", func(t *testing.T) {
		inst := &AlgoInstance{cmd: &exec.Cmd{}, stopping: true}
		if markHealthyIfRunning(inst) {
			t.Fatal("expected a stopping instance to remain unhealthy")
		}
		if inst.healthy.Load() {
			t.Fatal("healthy flag must remain false")
		}
	})
}
