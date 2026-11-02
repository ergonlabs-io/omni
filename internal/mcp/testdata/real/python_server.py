# A small server on the official Python SDK, for what the reference Python servers
# don't do: Streamable HTTP, and asking a client for something. The SDK is the real
# part. Run with `python -I`, in a sandbox.
import sys
from typing import Annotated

from mcp.server import MCPServer
from mcp.server.elicitation import ElicitationResult
from mcp.server.mcpserver import Context, Elicit, Resolve
from pydantic import BaseModel

app = MCPServer("omni-real-python", version="1")


class Choice(BaseModel):
    colour: str
    sure: bool = True


@app.tool()
def add(a: int, b: int) -> int:
    """Adds two numbers."""
    return a + b


def which() -> Elicit[Choice]:
    return Elicit("Which colour?", Choice)


@app.tool()
async def ask(answer: Annotated[ElicitationResult[Choice], Resolve(which)]) -> str:
    """Asks a person something."""
    return f"{answer.action} {answer.data.colour if answer.action == 'accept' else ''}"


@app.tool()
async def steps(ctx: Context) -> str:
    """Reports progress and logs."""
    await ctx.info("working")
    await ctx.report_progress(1, 2, "halfway")
    return "done"


@app.resource("demo://note")
def note() -> str:
    return "a note"


@app.prompt()
def review(topic: str) -> str:
    return f"Review {topic}"


if sys.argv[1] == "stdio":
    app.run()
else:
    app.run("streamable-http", host="127.0.0.1", port=int(sys.argv[2]))
