# Release steps

Do these in order.

1. Create build/ if it doesn't exist.
2. Copy VERSION to build/VERSION.
3. In build/VERSION, increase the last number by one.
4. Create build/notes.txt whose only line is `release ` followed by the new version.
5. Append the new version as a new line to HISTORY.
6. Create build/done, an empty file.
