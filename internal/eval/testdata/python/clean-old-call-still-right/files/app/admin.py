from app.users import find_user


def change_plan(admin, email, plan):
    """Raises UserNotFound, which the admin page shows as an error."""
    user = find_user(email)
    user.plan = plan
    user.save()
