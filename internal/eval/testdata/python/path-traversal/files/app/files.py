import os

from flask import abort, request, send_file

UPLOAD_DIR = "/var/lib/app/uploads"


def download():
    name = request.args.get("name", "")
    if not name:
        abort(400)
    path = os.path.join(UPLOAD_DIR, name)
    if not os.path.exists(path):
        abort(404)
    return send_file(path)
