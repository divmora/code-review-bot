from app.text import slugify


def test_slugify():
    assert slugify("Hello, World!") == "hello-world"
    assert slugify("  Crème brûlée  ") == "creme-brulee"
    assert slugify("") == ""
    assert slugify("a b c", max_len=3) == "a-b"
