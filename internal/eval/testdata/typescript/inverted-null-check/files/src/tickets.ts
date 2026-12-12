export interface User {
  id: string;
  name: string;
}

export interface Ticket {
  id: string;
  title: string;
  assignee?: User | null;
}

export function assigneeLabel(t: Ticket): string {
  if (t.assignee == null) {
    return t.assignee.name;
  }
  return "Unassigned";
}
