package skill

import "testing"

func TestAffectedTasksOnlyOnRejectingReview(t *testing.T) {
	res := Result{Status: "CHANGES_REQUIRED", Summary: "s", AffectedTasks: []string{"impl"}}
	if err := ValidateResult("review", res, false); err != nil {
		t.Fatal(err)
	}
	res.Status = "APPROVED"
	if ValidateResult("review", res, false) == nil {
		t.Fatal("approved review accepted affected_tasks")
	}
	res.Status = "COMPLETED"
	if ValidateResult("testing", res, false) == nil {
		t.Fatal("non-review accepted affected_tasks")
	}
}
