package taskcenter

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"sort"
	"time"

	"github.com/onlyLTY/dockerCopilot/internal/module"
	"github.com/onlyLTY/dockerCopilot/internal/svc"
	"github.com/onlyLTY/dockerCopilot/internal/utiles/composefile"
)

type Task struct {
	ID        string `json:"id"`
	Type      string `json:"type"`
	Name      string `json:"name"`
	Status    string `json:"status"`
	Phase     string `json:"phase,omitempty"`
	Message   string `json:"message,omitempty"`
	Progress  int    `json:"progress,omitempty"`
	Source    string `json:"source"`
	CanCancel bool   `json:"canCancel"`
	CreatedAt string `json:"createdAt"`
	UpdatedAt string `json:"updatedAt"`
	Detail    any    `json:"detail,omitempty"`
}

type TaskSnapshot struct {
	GeneratedAt string `json:"generatedAt"`
	Tasks       []Task `json:"tasks"`
}

func BuildSnapshot(ctx context.Context, svcCtx *svc.ServiceContext) TaskSnapshot {
	if ctx == nil {
		ctx = context.Background()
	}
	now := time.Now().UTC()
	tasks := make([]Task, 0, 16)

	for _, record := range svcCtx.UpdateRecords.List() {
		tasks = append(tasks, FromUpdateRecord(record, now))
	}

	svcCtx.ForEachProgress(func(taskID string, progress svc.TaskProgress) {
		status := "running"
		if progress.IsDone {
			status = "succeeded"
		}
		progressValue := progress.Percentage
		if progressValue < 0 {
			progressValue = 0
		}
		if progressValue > 100 {
			progressValue = 100
		}
		name := progress.Name
		if name == "" {
			name = progress.DetailMsg
		}
		tasks = append(tasks, Task{
			ID:        taskID,
			Type:      "operation",
			Name:      name,
			Status:    status,
			Phase:     progress.Message,
			Message:   progress.DetailMsg,
			Progress:  progressValue,
			Source:    "server",
			CreatedAt: now.Format(time.RFC3339),
			UpdatedAt: now.Format(time.RFC3339),
		})
	})

	jobs, err := svcCtx.ComposeExecutor.Jobs(20)
	if err == nil {
		for _, job := range jobs {
			tasks = append(tasks, FromComposeJob(job, now))
		}
	}

	sort.SliceStable(tasks, func(i, j int) bool {
		return tasks[i].UpdatedAt > tasks[j].UpdatedAt
	})
	return TaskSnapshot{GeneratedAt: now.Format(time.RFC3339), Tasks: tasks}
}

func FromUpdateRecord(record module.ContainerUpdateRecord, now time.Time) Task {
	status := record.Status
	if status == "" {
		status = "running"
	}
	return Task{
		ID:        record.ID,
		Type:      "container-update",
		Name:      record.ContainerName,
		Status:    status,
		Phase:     record.Phase,
		Message:   record.Error,
		Source:    "api",
		CanCancel: record.Status == module.StatusRunning && record.Phase == module.PhasePulling,
		CreatedAt: formatTime(record.CreatedAt, now),
		UpdatedAt: formatTime(record.UpdatedAt, now),
		Detail:    record,
	}
}

func FromComposeJob(job composefile.JobView, now time.Time) Task {
	updatedAt := now
	if job.UpdatedAt != nil {
		updatedAt = *job.UpdatedAt
	}
	return Task{
		ID:        job.ID,
		Type:      "compose",
		Name:      job.Filename,
		Status:    string(job.Status),
		Phase:     string(job.Action),
		Source:    "api",
		CanCancel: job.Status == composefile.StatusQueued || job.Status == composefile.StatusRunning,
		CreatedAt: formatTime(job.CreatedAt, now),
		UpdatedAt: formatTime(updatedAt, now),
		Detail:    job,
	}
}

func formatTime(value time.Time, fallback time.Time) string {
	if value.IsZero() {
		value = fallback
	}
	return value.UTC().Format(time.RFC3339)
}

func Handler(svcCtx *svc.ServiceContext) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": 200,
			"msg":  "success",
			"data": BuildSnapshot(r.Context(), svcCtx),
		})
	}
}

func SnapshotJSON(svcCtx *svc.ServiceContext) ([]byte, error) {
	return json.Marshal(BuildSnapshot(context.Background(), svcCtx))
}

func SnapshotDigest(svcCtx *svc.ServiceContext) string {
	data, err := SnapshotJSON(svcCtx)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
