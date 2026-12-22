from app.users import find_user_or_none


def reset_password(request):
    user = find_user_or_none(request.email)
    if user is not None:
        user.send_reset_link()
    return {"ok": True}
