import { api } from "../api";
import { saveFile } from "../download";

export async function downloadStatement(accountId, month) {
  const file = await api.get(`/accounts/${accountId}/statements/${month}`);
  saveFile(file.blob, `statement-${month}.pdf`);
}
