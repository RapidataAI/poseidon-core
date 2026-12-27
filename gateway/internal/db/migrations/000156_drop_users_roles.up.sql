-- Roles come from role bindings and Helm's admin list; nothing reads a stored role.
ALTER TABLE users DROP COLUMN roles;
