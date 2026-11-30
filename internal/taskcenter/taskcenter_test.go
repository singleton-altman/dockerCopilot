package taskcenter

import (
	"testing"
	"time"

	"github.com/onlyLTY/dockerCopilot/internal/module"
	"github.com/onlyLTY/dockerCopilot/internal/utiles/composefile"
)

func TestFromUpdateRecordMapsLifecycle(t *testing.T) {
	now := time.Now()
	task := FromUpdateRecord(module.ContainerUpdateRecord{
		ID:            "update-1",
		ContainerName: "web",
		Status:        module.StatusRunning,
		Phase:         module.PhasePulling,
		CreatedAt:     now,
		UpdatedAt:     now,
	}, now)

	if task.Type != "container-update" || task.Status != "running" || !task.CanCancel {
		t.Fatalf("task: %+v", task)
	}
}

func TestFromComposeJobMapsStatus(t *testing.T) {
	now := time.Now()
	job := composefile.JobView{
		ID:        "compose-1",
		Filename:  "web.yaml",
		Action:    composefile.ActionDeploy,
		Status:    composefile.StatusRunning,
		CreatedAt: now,
		UpdatedAt: &now,
	}
	task := FromComposeJob(job, now)

	if task.Type != "compose" || task.Status != "running" || task.Phase != "deploy" || !task.CanCancel {
		t.Fatalf("task: %+v", task)
	}
}
