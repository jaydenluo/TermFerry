package service

import (
	"bytes"
	"encoding/base64"
	"image"
	"image/png"
	"io"
	"net/http"
	"testing"

	"github.com/google/uuid"
)

func TestAgentImagesAndCheckpoint(t *testing.T) {
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 10, 10))); err != nil {
		t.Fatal(err)
	}
	url := "data:image/png;base64," + base64.StdEncoding.EncodeToString(buf.Bytes())
	s, _, _, _ := agentFixture(t, func(w http.ResponseWriter, r *http.Request) {
		data, err := io.ReadAll(r.Body)
		if err != nil || !bytes.Contains(data, []byte(url)) || !bytes.Contains(data, []byte("untrusted visual evidence")) {
			t.Error("image or instructions missing")
		}
		agentFixtureAnswer(w, "fixture answer", "[]")
	})
	in := AgentInput{Mode: AgentAsk, Goal: "explain", Images: []string{url}}
	result, err := s.RunAgent(t.Context(), in, nil, nil)
	if err != nil || result.Status != "completed" {
		t.Fatalf("%+v %v", result, err)
	}
	id := uuid.NewString()
	in.Mode = AgentExecute
	task, err := s.CreateAgentTask(id, in, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := task.Pause(); err != nil {
		t.Fatal(err)
	}
	record, err := s.db.AgentTask(id)
	if err != nil || bytes.Contains(record.Data, []byte(url)) {
		t.Fatal("raw image in snapshot or missing snapshot")
	}
	reloaded, err := s.LoadAgentTask(id)
	if err != nil {
		t.Fatal(err)
	}
	input, err := reloaded.RebindSelections(nil)
	if err != nil || len(input.Images) != 1 || input.Images[0] != url {
		t.Fatal("image missing on resume")
	}
	if err := reloaded.Resume(); err != nil {
		t.Fatal(err)
	}
	if _, err := reloaded.Finish(AgentRunResult{TaskID: id, Status: "completed"}, nil); err != nil {
		t.Fatal(err)
	}
	record, err = s.db.AgentTask(id)
	if err != nil || bytes.Contains(record.Data, []byte("encryptedImages")) || bytes.Contains(record.Data, []byte(url)) {
		t.Fatal("completed task retained image")
	}
}
