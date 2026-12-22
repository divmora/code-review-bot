import { siteName } from "./site";

/** Title shown in the page header. */
export function headerTitle(page: string): string {
  return page === "" ? siteName : `${page} · ${siteName}`;
}
