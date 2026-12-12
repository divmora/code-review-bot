import re
import unicodedata


def truncate(s: str, n: int) -> str:
    return s if len(s) <= n else s[: n - 1] + "…"


def slugify(title: str, max_len: int = 64) -> str:
    """Lower-case ASCII words joined by hyphens, at most max_len characters."""
    ascii_title = unicodedata.normalize("NFKD", title).encode("ascii", "ignore").decode()
    words = re.findall(r"[a-z0-9]+", ascii_title.lower())
    slug = "-".join(words)
    return slug[:max_len].rstrip("-")
