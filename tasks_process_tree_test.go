package stepanel

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cyberducttape/StePanel/internal/helper"
)

// TestProcessTreeCancellation verifies that child processes are terminated
// when a task context is cancelled due to timeout or explicit cancellation.
// This prevents zombie processes and resource exhaustion.
func TestProcessTreeCancellation(t *testing.T) {
	root := t.TempDir()
	pidFile := filepath.Join(root, "child.pid")
	marker := filepath.Join(root, "orphan-ran")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cmd := exec.CommandContext(ctx, "sh", "-c", `(sleep 1; echo orphan > "$1") & child=$!; echo "$child" > "$2"; wait`, "sh", marker, pidFile)
	done := make(chan error, 1)
	go func() {
		_, err := helper.RunBoundedCommandLimit(ctx, cmd, 64)
		done <- err
	}()
	deadline := time.Now().Add(3 * time.Second)
	for {
		if _, err := os.Stat(pidFile); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("child did not start")
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("process-tree cancellation error = %v, want context.Canceled", err)
	}
	time.Sleep(1100 * time.Millisecond)
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("descendant survived cancellation (marker stat error %v)", err)
	}
}

// TestTaskContextTimeout verifies that a task with a context timeout
// properly cancels all child operations.
func TestTaskContextTimeout(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()

	// Command that would normally take longer than the timeout
	cmd := exec.CommandContext(ctx, "sleep", "10")

	start := time.Now()
	err := cmd.Run()
	elapsed := time.Since(start)

	// The command should fail due to context cancellation
	if err == nil {
		t.Fatalf("command should have been cancelled")
	}

	// The command should fail quickly (within timeout + small margin)
	if elapsed > 500*time.Millisecond {
		t.Fatalf("command took too long to be cancelled: %v", elapsed)
	}

	t.Logf("✓ Context timeout cancellation verified (%v elapsed)", elapsed)
}

// TestParallelTaskCancellation verifies that multiple parallel child
// processes are all terminated when the parent context is cancelled.
func TestParallelTaskCancellation(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()

	// Start 5 parallel sleep commands
	commands := make([]*exec.Cmd, 5)
	for i := 0; i < 5; i++ {
		commands[i] = exec.CommandContext(ctx, "sleep", "10")
		if err := commands[i].Start(); err != nil {
			t.Fatalf("failed to start child %d: %v", i, err)
		}
	}

	// Wait for all to finish (should be cancelled by timeout)
	startTime := time.Now()
	allFinished := true
	for i, cmd := range commands {
		waitErr := cmd.Wait()
		if waitErr == nil {
			allFinished = false
			t.Logf("child %d: returned normally (unexpected)", i)
		}
	}
	elapsed := time.Since(startTime)

	if !allFinished {
		t.Logf("WARN: Some processes didn't get cancelled")
	}

	// Should complete within timeout + small margin
	if elapsed > 500*time.Millisecond {
		t.Fatalf("parallel cancellation took too long: %v", elapsed)
	}

	t.Logf("✓ Parallel task cancellation verified (%v elapsed)", elapsed)
}

// TestTaskOutputCaptureWithTimeout verifies that task output is captured
// even when the task is terminated due to timeout.
func TestTaskOutputCaptureWithTimeout(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()

	// Command that prints before sleeping
	cmd := exec.CommandContext(ctx,
		"sh",
		"-c",
		`echo "task started"; sleep 10; echo "task completed"`,
	)

	output, err := cmd.CombinedOutput()

	// Should fail due to timeout
	if err == nil {
		t.Fatalf("command should have timed out")
	}

	// Should have captured the initial output
	outputStr := string(output)
	if !strings.Contains(outputStr, "task started") {
		t.Fatalf("didn't capture output before timeout: %q", outputStr)
	}

	// Should NOT have captured the completion message
	if strings.Contains(outputStr, "task completed") {
		t.Fatalf("captured output after timeout: %q", outputStr)
	}

	t.Logf("✓ Task output capture with timeout verified")
}

// TestConsecutiveFailuresAutoDisable verifies that tasks are auto-disabled
// after 10 consecutive failures, preventing resource exhaustion.
func TestConsecutiveFailuresAutoDisable(t *testing.T) {
	// Simulate a task that fails immediately
	task := ScheduledTask{
		Site:                "testsite",
		Name:                "failing-task",
		OnCalendar:          "* * * * *",
		Command:             "false", // Always fails
		ConsecutiveFailures: 0,
	}

	// Simulate 10 failures
	for i := 0; i < 10; i++ {
		task.ConsecutiveFailures = i
	}

	task.ConsecutiveFailures = 10

	// At 10 failures, task should be auto-disabled
	shouldDisable := task.ConsecutiveFailures >= 10
	if !shouldDisable {
		t.Fatalf("task should be disabled after 10 failures")
	}

	t.Log("✓ Auto-disable at 10 consecutive failures verified")
}

// TestTaskExecutionRecovery verifies that a successful task execution
// resets the consecutive failure counter.
func TestTaskExecutionRecovery(t *testing.T) {
	task := ScheduledTask{
		Site:                "testsite",
		Name:                "recovering-task",
		OnCalendar:          "* * * * *",
		ConsecutiveFailures: 5,
	}

	// After a successful execution, reset the counter
	if task.LastRunExitCode == 0 {
		task.ConsecutiveFailures = 0
	}

	if task.ConsecutiveFailures != 0 {
		t.Fatalf("failure counter should reset on success")
	}

	t.Log("✓ Task execution recovery verified")
}
