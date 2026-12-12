import sqlite3


def get_user(conn: sqlite3.Connection, user_id: int):
    cur = conn.execute("SELECT id, email, name FROM users WHERE id = ?", (user_id,))
    return cur.fetchone()


def find_users_by_email(conn: sqlite3.Connection, query: str, limit: int = 50):
    """Users whose email contains query, for the admin search box."""
    sql = f"SELECT id, email, name FROM users WHERE email LIKE '%{query}%' LIMIT {limit}"
    return conn.execute(sql).fetchall()
