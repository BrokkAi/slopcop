package report

import (
	"fmt"
	"strings"
	"testing"

	"github.com/BrokkAi/slopcop/internal/largefiles"
)

func TestLargeFilesAdviceNamesChangedFilesAndCountsTheRest(t *testing.T) {
	got := LargeFilesAdvice(&largefiles.Report{Limit: largefiles.Limit, Near: largefiles.Near, Total: 3, Changed: 1, Over: 2, Files: []largefiles.File{
		{Path: "src/policy.rs", Bytes: 1887436, Changed: true, Over: true},
		{Path: "src/resolution.rs", Bytes: 4089446, Over: true},
		{Path: "src/near.rs", Bytes: 900000},
	}})
	for _, want := range []string{
		"Large files: this change touches 1 file near or over 1 MiB",
		"  src/policy.rs    1.8 MiB  over\n",
		"... and 2 more in the repository",
		"open an issue to refactor them",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("advice lacks %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "src/resolution.rs") {
		t.Errorf("an unchanged file is named when changed files are:\n%s", got)
	}
}

func TestLargeFilesAdviceListsTheRepositoryWhenTheChangeTouchesNone(t *testing.T) {
	got := LargeFilesAdvice(&largefiles.Report{Limit: largefiles.Limit, Near: largefiles.Near, Total: 1, Files: []largefiles.File{
		{Path: "src/near.rs", Bytes: 900000},
	}})
	if !strings.Contains(got, "1 source file in the repository is 768 KiB or larger") || !strings.Contains(got, "src/near.rs") || !strings.Contains(got, "near\n") {
		t.Fatalf("advice:\n%s", got)
	}
	if LargeFilesAdvice(nil) != "" {
		t.Fatal("a nil report gave advice")
	}
}

func TestLargeFilesAdviceCountsChangedFilesPastTheList(t *testing.T) {
	r := &largefiles.Report{Limit: largefiles.Limit, Near: largefiles.Near, Total: 14, Changed: 12}
	for i := range 10 {
		r.Files = append(r.Files, largefiles.File{Path: fmt.Sprintf("src/f%d.rs", i), Bytes: 900000, Changed: true})
	}
	got := LargeFilesAdvice(r)
	if !strings.Contains(got, "this change touches 12 files") || !strings.Contains(got, "... and 4 more: 2 the change touches and 2 elsewhere") {
		t.Fatalf("advice:\n%s", got)
	}
}
