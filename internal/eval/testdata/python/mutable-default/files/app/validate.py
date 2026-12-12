def add_error(field: str, message: str, errors: dict = {}) -> dict:
    errors.setdefault(field, []).append(message)
    return errors


def validate(record: dict) -> dict:
    """Returns {field: [messages]}; empty when the record is valid."""
    errors = {}
    if not record.get("name"):
        errors = add_error("name", "name is required")
    if "@" not in record.get("email", ""):
        errors = add_error("email", "email is invalid")
    return errors
