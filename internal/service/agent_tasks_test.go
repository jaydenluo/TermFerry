package service

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"termferry/internal/sshx"
	"termferry/internal/store"
)

func TestAgentTaskPauseAndPlanReview(t *testing.T) {
	var writes atomic.Int32
	var modelTurns atomic.Int32
	entered := make(chan struct{})
	finishWrite := make(chan struct{})
	var handle string
	s, session, granted, _ := agentFixture(t, func(w http.ResponseWriter, r *http.Request) {
		modelTurns.Add(1)
		body, _ := agentRequestBody(t, r)
		path := "before.txt"
		if strings.Contains(body, "review revised target") {
			path = "after.txt"
		}
		if writes.Load() > 0 {
			agentFixtureAnswer(w, "done", `["E2"]`)
			return
		}
		agentFixtureCall(w, 1, "fixture.task_write", handle, `{"path":"`+path+`"}`, "")
	})
	handle = granted
	type args struct {
		Path string `json:"path"`
	}
	if err := registerTool(s, "fixture.task_write", ToolWorkspaceResource, ToolWrite, func(args) error { return nil },
		func(_ context.Context, _ ToolTarget, p args) (ToolOutput, error) {
			if p.Path != "after.txt" {
				t.Errorf("stale plan dispatched %s", p.Path)
			}
			writes.Add(1)
			close(entered)
			select {
			case <-finishWrite:
			case <-t.Context().Done():
			}
			return ToolOutput{Content: "applied"}, nil
		}); err != nil {
		t.Fatal(err)
	}
	if err := s.configureToolChange("fixture.task_write", toolChangePolicy{manual: true, inspect: func(_ context.Context, _ ToolTarget, args json.RawMessage) (ToolChangePreview, error) {
		return ToolChangePreview{Version: "version", Command: string(args), Impact: "fixture", Verification: "fixture", Recovery: "fixture", Risk: "low"}, nil
	}}); err != nil {
		t.Fatal(err)
	}
	reviews := make(chan ToolApproval, 2)
	s.SetToolApprovalHandler(func(ctx context.Context, approval ToolApproval) bool {
		reviews <- approval
		if strings.Contains(approval.Command, "before.txt") {
			<-ctx.Done()
		}
		return true
	})
	task, err := s.CreateAgentTask(uuid.NewString(), AgentInput{Mode: AgentExecute, Goal: "write fixture"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	run := func() (AgentRunResult, error) {
		return task.Finish(s.RunAgentTask(t.Context(), task, task.Input(), session, []string{handle}, nil))
	}
	done := make(chan AgentRunResult, 1)
	go func() {
		result, err := run()
		if err != nil {
			t.Error(err)
		}
		done <- result
	}()
	select {
	case review := <-reviews:
		if review.TaskID != task.state.ID || !strings.Contains(review.Command, "before.txt") {
			t.Fatalf("wrong first approval: %+v", review)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("approval never opened")
	}
	if view := task.View(true); view.Status != "waiting_approval" || view.Steps[0].Status != "waiting_approval" {
		t.Fatalf("wrong approval state: %+v", view)
	}
	if err := task.Pause(); err != nil {
		t.Fatal(err)
	}
	select {
	case result := <-done:
		if result.Status != "paused" || writes.Load() != 0 {
			t.Fatalf("pause dispatched stale action: %+v, %d", result, writes.Load())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("pause did not close approval")
	}
	if err := task.EditPlan("review revised target"); err != nil {
		t.Fatal(err)
	}
	if err := task.Resume(); err != nil {
		t.Fatal(err)
	}
	go func() {
		result, err := run()
		if err != nil {
			t.Error(err)
		}
		done <- result
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("approved write did not open")
	}
	if review := <-reviews; review.TaskID != task.state.ID || !strings.Contains(review.Command, "after.txt") {
		t.Fatalf("fresh approval missing %+v", review)
	}
	if err := task.Pause(); err != nil {
		t.Fatal(err)
	}
	if view := task.View(true); view.Status != "paused" || view.Steps[1].Status != "running" {
		t.Fatalf("in-flight step not visible: %+v", view)
	}
	close(finishWrite)
	select {
	case result := <-done:
		if result.Status != "paused" || modelTurns.Load() != 2 {
			t.Fatalf("pause let the runner issue another action: %+v turns=%d", result, modelTurns.Load())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("in-flight pause did not finish")
	}
	if err := task.Resume(); err != nil {
		t.Fatal(err)
	}
	completed, err := run()
	if err != nil || completed.Status != "completed" || writes.Load() != 1 || modelTurns.Load() != 3 {
		t.Fatalf("resume result %+v err=%v writes=%d turns=%d", completed, err, writes.Load(), modelTurns.Load())
	}
}

func TestAgentTaskRecoversLostSSHReceiptAndCancellation(t *testing.T) {
	data, home := t.TempDir(), t.TempDir()
	s, session, handle := processService(t, data, home, "fixture")
	path := filepath.Join(data, "checkpoints.db")
	database, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	service := &Service{db: database}
	create := func(command string) (string, sshx.AgentProcessRequest) {
		id := uuid.NewString()
		task, err := service.CreateAgentTask(id, AgentInput{Mode: AgentExecute, Goal: "isolated task"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		request := sshx.AgentProcessRequest{Operation: "job", ID: uuid.NewString(), Command: command}
		raw, _ := json.Marshal(request)
		ctx, err := task.beginStep(t.Context(), agentAction{Name: "shell.process", Resource: handle, Arguments: raw}, []string{handle}, "fixture-digest", true)
		if err != nil {
			t.Fatal(err)
		}
		call, err := session.startAgentProcessTool(ctx, handle, raw)
		if err != nil {
			t.Fatal(err)
		}
		if result := <-call.Done; result.Status != ToolSucceeded {
			t.Fatalf("fixture process failed: %+v", result)
		}
		// Simulate exit between remote dispatch and saving the tool result.
		return id, request
	}
	firstID, request := create("printf 'once\\n' >> receipts.txt")
	processWait(t, session, handle, request, "exited")
	waitingID, remote := create("sleep 30")
	processWait(t, session, handle, remote, "running")
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}

	s2, session2, freshHandle := processService(t, data, home, "fixture")
	database, err = store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	service.db = database
	s.CloseToolSession(session)
	first, err := service.LoadAgentTask(firstID)
	if err != nil {
		t.Fatal(err)
	}
	if first.View(false).Status != "interrupted" {
		t.Fatal("abandoned run not shown as interrupted")
	}
	if err := first.reconcile(t.Context(), session2, []string{freshHandle}); err != nil {
		t.Fatal(err)
	}
	if result, seen := first.checkpoint(); !seen["fixture-digest"] || len(result.Evidence) != 1 {
		t.Fatalf("completed step would replay: %+v %v", result, seen)
	}
	if contents, err := os.ReadFile(filepath.Join(home, "receipts.txt")); err != nil || string(contents) != "once\n" {
		t.Fatalf("write was replayed: %q %v", contents, err)
	}

	waiting, err := service.LoadAgentTask(waitingID)
	if err != nil {
		t.Fatal(err)
	}
	if err := waiting.RequestCancel(false); err != nil {
		t.Fatal(err)
	}
	if waiting.View(false).Status != "cancel_pending" {
		t.Fatal("unconfirmed cancellation marked terminal")
	}
	s2.SetToolApprovalHandler(func(context.Context, ToolApproval) bool {
		t.Error("recovery requested a new approval")
		return false
	})
	deadline := time.Now().Add(5 * time.Second)
	for {
		err = waiting.reconcile(t.Context(), session2, []string{freshHandle})
		result, _ := waiting.Finish(AgentRunResult{}, err)
		if err == nil {
			if result.Status != "canceled" {
				t.Fatalf("confirmed stop not terminal: %+v", result)
			}
			break
		}
		if !errors.Is(err, ErrToolRecoveryRequired) || result.Status != "cancel_pending" || time.Now().After(deadline) {
			t.Fatalf("cancellation did not reconcile: %+v %v", result, err)
		}
		time.Sleep(100 * time.Millisecond)
	}
	processWait(t, session2, freshHandle, remote, "canceled")
}

func TestAgentTaskRecoversManagedFileWithoutReapplying(t *testing.T) {
	s, session := c03Service(t)
	s.dataDir = t.TempDir()
	db, err := store.Open(filepath.Join(s.dataDir, "agent-tasks.db"))
	if err != nil {
		t.Fatal(err)
	}
	s.db = db
	t.Cleanup(func() { _ = db.Close() })
	root := c03Root(t)
	c03Write(t, root, "config", "before", 0600)
	var applies atomic.Int32
	var inspections atomic.Int32
	s.workspaces["ws"].conn = c03SSH(t, nil, func(raw []byte) []byte {
		var input struct {
			Operation string `json:"operation"`
		}
		_ = json.Unmarshal(raw, &input)
		if input.Operation == "apply" {
			applies.Add(1)
		}
		if input.Operation == "inspect_applied" {
			inspections.Add(1)
		}
		return raw
	})
	handle := c03Grant(t, s, session, "ws", ToolDirectoryResource, root, ToolWrite)
	s.SetToolApprovalHandler(func(context.Context, ToolApproval) bool { return true })
	id := uuid.NewString()
	task, err := s.CreateAgentTask(id, AgentInput{Mode: AgentExecute, Goal: "isolated file change"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	raw := json.RawMessage(`{"path":"config","content":"after"}`)
	ctx, err := task.beginStep(t.Context(), agentAction{Name: "files.write", Resource: handle, Arguments: raw}, []string{handle}, "write", false)
	if err != nil {
		t.Fatal(err)
	}
	call, err := session.Start(ctx, ToolRequest{Name: "files.write", Resource: handle, Arguments: raw})
	if err != nil {
		t.Fatal(err)
	}
	if result := <-call.Done; result.Status != ToolSucceeded {
		t.Fatalf("write failed: %v", result.Err)
	}

	reopened, err := store.Open(filepath.Join(s.dataDir, "agent-tasks.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	task, err = (&Service{db: reopened}).LoadAgentTask(id)
	if err != nil {
		t.Fatal(err)
	}
	if !task.state.Steps[0].Dispatched || strings.Contains(string(task.state.Steps[0].Action.Arguments), "after") {
		t.Fatal("checkpoint lacks the dispatch marker or retained the file payload")
	}
	s.SetToolApprovalHandler(func(context.Context, ToolApproval) bool {
		t.Error("read-only reconciliation requested approval")
		return false
	})
	if err := task.reconcile(t.Context(), session, []string{handle}); err != nil {
		t.Fatal(err)
	}
	if view := task.View(false); view.Steps[0].Status != "succeeded" || applies.Load() != 1 || inspections.Load() != 1 {
		t.Fatalf("reconciliation did not confirm exactly one write: %+v applies=%d inspections=%d", view, applies.Load(), inspections.Load())
	}
	c03File(t, root, "config", "after")
}
