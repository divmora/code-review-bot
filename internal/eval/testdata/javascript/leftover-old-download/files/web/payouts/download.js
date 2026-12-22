import { api } from "../api";
import { saveWithAnchor } from "../download";

export async function downloadPayouts(month) {
  const file = await api.get(`/payouts/${month}`);
  saveWithAnchor(file.blob, `payouts-${month}.xlsx`);
}
