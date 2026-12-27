-- What spawned a chat that nobody watches (a module's background run); NULL is an ordinary chat.
ALTER TABLE chats ADD COLUMN taint text;
