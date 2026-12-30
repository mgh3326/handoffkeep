package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"strconv"
	"time"

	"github.com/mgh3326/handoffkeep/client"
	"github.com/mgh3326/handoffkeep/internal/attachmentarchive"
)

// attachRestoreCmd verifies archived copies by digest and optionally uploads
// them to restore hk's hot attachment objects.
func attachRestoreCmd(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("attach restore", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	root := fs.String("root", "", "Drive 마운트 아카이브 루트")
	task := fs.String("task", "", "hk 작업 ID")
	apply := fs.Bool("apply", false, "검증한 아카이브 바이트 업로드 (기본값은 드라이런)")
	readTimeout := fs.Duration("read-timeout", 5*time.Minute, "아카이브 파일별 최대 읽기 시간")
	rc := remoteClient(fs)
	ordered, err := splitArgs(args, "root", "task", "read-timeout", "url", "token")
	if err != nil {
		return err
	}
	if err := fs.Parse(ordered); err != nil {
		return err
	}
	if *root == "" || *task == "" {
		return errors.New("attach restore에는 --root와 --task가 필요합니다")
	}
	taskID, err := strconv.ParseInt(*task, 10, 64)
	if err != nil || taskID <= 0 || strconv.FormatInt(taskID, 10) != *task {
		return errors.New("--task는 양의 작업 ID여야 합니다")
	}
	if *readTimeout <= 0 {
		return errors.New("--read-timeout은 양수여야 합니다")
	}
	if fs.NArg() == 0 {
		return errors.New("attach restore에는 SHA-256 다이제스트가 하나 이상 필요합니다")
	}
	digests := make([]string, 0, fs.NArg())
	seen := make(map[string]bool, fs.NArg())
	for _, sha := range fs.Args() {
		if !attachmentarchive.ValidAttachmentDigest(sha) {
			return fmt.Errorf("잘못된 SHA-256 다이제스트: %q", sha)
		}
		if seen[sha] {
			return fmt.Errorf("SHA-256 다이제스트가 중복되었습니다: %s", sha)
		}
		seen[sha] = true
		digests = append(digests, sha)
	}
	if err := mustClient(rc); err != nil {
		return err
	}
	sum, err := attachmentarchive.Restore(context.Background(), client.Client(*rc), attachmentarchive.RestoreOptions{
		Root: *root, TaskID: taskID, Digests: digests, Apply: *apply, ReadTimeout: *readTimeout,
	})
	if err != nil {
		return err
	}
	if err := printJSON(out, sum); err != nil {
		return err
	}
	if len(sum.Failed) > 0 {
		return exitCodeError{code: 1, err: errors.New("일부 첨부 파일 복원에 실패했습니다")}
	}
	return nil
}

// attachArchiveCmd copies attachments whose every referring task is closed
// into the Drive archive and records each copy with hk (design
// 2026-11-16/hk-attachment-archive). It is a dry run unless --apply is set.
func attachArchiveCmd(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("attach archive", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	root := fs.String("root", "", "Drive mount that holds the "+attachmentarchive.MarkerFile+" marker")
	apply := fs.Bool("apply", false, "copy, verify, write manifests and record; the default is a dry run")
	limit := fs.Int("limit", 0, "most candidates to process (0 = all)")
	rc := remoteClient(fs)
	if e := fs.Parse(args); e != nil {
		return e
	}
	if fs.NArg() != 0 {
		return errors.New("attach archive takes no positional arguments")
	}
	if *limit < 0 {
		return errors.New("--limit must not be negative")
	}
	if e := mustClient(rc); e != nil {
		return e
	}
	sum, e := attachmentarchive.Archive(context.Background(), client.Client(*rc), attachmentarchive.Options{
		Root:  *root,
		Apply: *apply,
		Limit: *limit,
	})
	if e != nil {
		return e
	}
	return printJSON(out, sum)
}

// attachDriveLinksCmd records the Google Drive file id of archived copies hk
// has none for, read from the files' extended attributes (hk 11935). It is a
// dry run unless --apply is set.
func attachDriveLinksCmd(args []string, out io.Writer, attrs attachmentarchive.AttributeReader) error {
	fs := flag.NewFlagSet("attach drive-links", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	root := fs.String("root", "", "Drive 마운트 아카이브 루트 ("+attachmentarchive.MarkerFile+" 표시 파일 필요)")
	apply := fs.Bool("apply", false, "읽은 Drive 파일 ID를 hk에 기록 (기본값은 드라이런)")
	limit := fs.Int("limit", 0, "확인할 최대 행 수 (0 = 전부)")
	rc := remoteClient(fs)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New("attach drive-links는 위치 인자를 받지 않습니다")
	}
	if *limit < 0 {
		return errors.New("--limit은 음수일 수 없습니다")
	}
	if err := mustClient(rc); err != nil {
		return err
	}
	sum, runErr := attachmentarchive.DriveLinks(context.Background(), client.Client(*rc), attrs, attachmentarchive.LinksOptions{
		Root: *root, Apply: *apply, Limit: *limit,
	})
	// A run that stopped part way still says what it did.
	if runErr != nil && sum.Missing == 0 {
		return runErr
	}
	if err := printJSON(out, sum); err != nil {
		return err
	}
	if runErr != nil {
		return runErr
	}
	if len(sum.Refused) > 0 {
		return exitCodeError{code: 1, err: errors.New("일부 Drive 링크가 거절되었습니다")}
	}
	return nil
}
