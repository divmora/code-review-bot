import { api } from "./api";
import { toast } from "./toast";

export async function publish(id: string, draft: string): Promise<boolean> {
  try {
    api.put(`/posts/${id}/draft`, { body: draft });
    await api.post(`/posts/${id}/publish`);
    return true;
  } catch (err) {
    toast.error(`Could not publish: ${String(err)}`);
    return false;
  }
}
