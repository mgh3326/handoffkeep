package store

import (
	"testing"
	"time"
)

// unitDeployDoc is one stored deploy-record document as the readers build it.
func unitDeployDoc(key, body string, created time.Time) StoredDeployRecord {
	return parseStoredDeployRecord(key, "sha-"+key, body, created)
}

// The notice names the boundary in KST. 2026-11-13 16:30 UTC is already
// 2026-11-14 01:30 KST, so the date printed must be the next day's.
func TestDeployLagNoticeTextBoundaryAndUnreadable(t *testing.T) {
	boundary := time.Date(2026, 11, 13, 16, 30, 0, 0, time.UTC)
	short := "배포 지연 경고: hk 서비스가 main보다 4개 변경사항 뒤처져 있습니다. 기준은 2026-11-14 01:30 KST 배포 기록입니다."
	long := short + " 그 뒤 형식이 맞지 않아 읽지 못한 배포 기록이 2건 있어 실제 지연은 더 작을 수 있습니다."
	if got := DeployLagNoticeText("hk", 4, boundary, 0); got != short {
		t.Fatalf("K=0 notice = %q, want %q", got, short)
	}
	if got := DeployLagNoticeText("hk", 4, boundary, 2); got != long {
		t.Fatalf("K=2 notice = %q, want %q", got, long)
	}
}

// Missing result, bad deployed_at and an undecodable body are unreadable; a
// valid failed record is not. Only unreadable records strictly after the final
// boundary count, and a record from the other prefix counts too.
func TestDeployScanCountsUnreadableAfterBoundary(t *testing.T) {
	day := func(hour int) time.Time { return time.Date(2026, 11, 10, hour, 0, 0, 0, time.UTC) }
	created := day(6)
	main := []StoredDeployRecord{
		unitDeployDoc("deploy/svc/20261110T010000Z", `{"schema":"deploy-record/v0","service":"svc","deployed_at":"2026-11-10T01:00:00Z"}`, created),
		unitDeployDoc("deploy/svc/20261110T020000Z", `{"schema":"deploy-record/v0","service":"svc","result":"success","deployed_at":"yesterday"}`, created),
		unitDeployDoc("deploy/svc/20261110T030000Z", `{"schema":`, created),
		unitDeployDoc("deploy/svc/20261110T040000Z", `{"schema":"deploy-record/v0","service":"svc","result":"failed","deployed_at":"2026-11-10T04:00:00Z"}`, created),
		unitDeployDoc("deploy/svc/20261110T050000Z", `{"schema":"deploy-record/v0","service":"svc","result":"success","deployed_at":"2026-11-10T05:00:00Z"}`, created),
		unitDeployDoc("deploy/svc/latest", `{"schema":"deploy-record/v0","service":"svc"}`, day(6)),
	}
	other := []StoredDeployRecord{
		unitDeployDoc("deploy/svc-old/20261110T050000Z", `{"schema":"deploy-record/v0","service":"svc"}`, created),
		unitDeployDoc("deploy/svc-old/20261110T003000Z", `{"schema":"deploy-record/v0","service":"svc"}`, created),
		unitDeployDoc("deploy/svc-old/20261110T070000Z", `{"schema":"deploy-record/v0","service":"svc"}`, created),
	}
	services := []deployScanService{{name: "svc", repo: "org/svc", prefixes: []string{"deploy/svc/", "deploy/svc-old/"}}}
	sc := assembleDeployScan(services, map[string]deployPage{
		"deploy/svc/":     readDeployPage(main, []string{"svc"}),
		"deploy/svc-old/": readDeployPage(other, []string{"svc"}),
	})
	if at := sc.boundary["svc"]; !at.Equal(day(5)) {
		t.Fatalf("boundary = %s, want %s", at, day(5))
	}
	// Counted: the no-time key at 06:00 (created_at) and the other prefix at
	// 07:00. Not counted: 01:00, 02:00, 03:00 and 00:30 are behind the boundary,
	// 05:00 is equal to it, and the 04:00 failure is readable.
	if got := len(sc.unreadable["svc"]); got != 7 {
		t.Fatalf("unreadable instants = %d, want 7 (every unreadable record before the boundary filter)", got)
	}
	if got := sc.unreadableAfter("svc"); got != 2 {
		t.Fatalf("unreadableAfter = %d, want 2", got)
	}
	if got := sc.unreadableAfter("missing"); got != 0 {
		t.Fatalf("unreadableAfter(no boundary) = %d, want 0", got)
	}
}

// The final boundary is the newest success across the service's prefixes. A
// record that is after prefix B's own newest success but before the boundary,
// which comes from prefix A, is not counted.
func TestDeployScanFinalBoundaryFromOtherPrefix(t *testing.T) {
	created := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	a := []StoredDeployRecord{
		unitDeployDoc("deploy/svc-a/20261105T000000Z", `{"schema":"deploy-record/v0","service":"svc","result":"success","deployed_at":"2026-11-05T00:00:00Z"}`, created),
	}
	b := []StoredDeployRecord{
		unitDeployDoc("deploy/svc-b/20261106T000000Z", `{"schema":"deploy-record/v0","service":"svc"}`, created),
		unitDeployDoc("deploy/svc-b/20261103T000000Z", `{"schema":"deploy-record/v0","service":"svc"}`, created),
		unitDeployDoc("deploy/svc-b/20261101T000000Z", `{"schema":"deploy-record/v0","service":"svc","result":"success","deployed_at":"2026-11-01T00:00:00Z"}`, created),
	}
	services := []deployScanService{{name: "svc", repo: "org/svc", prefixes: []string{"deploy/svc-a/", "deploy/svc-b/"}}}
	sc := assembleDeployScan(services, map[string]deployPage{
		"deploy/svc-a/": readDeployPage(a, []string{"svc"}),
		"deploy/svc-b/": readDeployPage(b, []string{"svc"}),
	})
	want := time.Date(2026, 11, 5, 0, 0, 0, 0, time.UTC)
	if at := sc.boundary["svc"]; !at.Equal(want) {
		t.Fatalf("boundary = %s, want prefix A's %s", at, want)
	}
	if got := sc.unreadableAfter("svc"); got != 1 {
		t.Fatalf("unreadableAfter = %d, want 1 (the 2026-11-06 record only)", got)
	}
}
