// Saves through a hidden link. Works in browsers only.
export function saveWithAnchor(blob, name) {
  const link = document.createElement("a");
  link.href = URL.createObjectURL(blob);
  link.download = name;
  link.click();
  URL.revokeObjectURL(link.href);
}

// Saves through the mobile app when the page runs inside it, and through
// the browser otherwise.
export function saveFile(blob, name) {
  if (window.AppBridge) {
    return window.AppBridge.saveFile(blob, name);
  }
  return saveWithAnchor(blob, name);
}
