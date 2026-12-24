// The files a service request points at (hk 10403), one block per task holding
// them, shown under the task's own files in the 첨부 section.
import { useState } from "react";
import type { ReferencedAttachments } from "../shared/boardApi";
import type { ReferencedGroup } from "../shared/boardTypes";
import { TaskAttachments } from "./TaskAttachments";

function Group({ group, startOpen }: { group: ReferencedGroup; startOpen: boolean }) {
  const [open, setOpen] = useState(startOpen);
  return (
    <section className="work-referenced-group">
      <h4>{group.task_id === 0 ? "작업에 묶이지 않은 파일" : <a href={`/ui/tasks/${group.task_id}`}>#{group.task_id} {group.title}</a>}</h4>
      <details open={open}>
        <summary
          onClick={event => {
            event.preventDefault();
            setOpen(!open);
          }}
        >
          파일 {group.attachments.length}개{group.truncated && " · 일부만 표시"}
        </summary>
        {/* A closed group mounts no media. */}
        {open && <TaskAttachments attachments={group.attachments} />}
      </details>
    </section>
  );
}

export function ReferencedFiles({ referenced }: { referenced: ReferencedAttachments }) {
  const { groups, truncated } = referenced;
  if (groups.length === 0 && !truncated) return null;
  return (
    <div className="work-referenced">
      {groups.length > 0 && <h3>이 요청이 가리키는 작업의 파일</h3>}
      {truncated && <p>가리키는 작업이 더 있습니다</p>}
      {groups.map((group, index) => <Group key={group.task_id} group={group} startOpen={index === 0} />)}
    </div>
  );
}
