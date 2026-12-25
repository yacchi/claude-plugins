import Sched.Json

partial def loop (stdin stdout : IO.FS.Stream) : IO Unit := do
  let line ← stdin.getLine
  if line.isEmpty then return
  unless line.trimAscii.isEmpty do
    stdout.putStrLn (Sched.reply line).compress
    stdout.flush
  loop stdin stdout

def main : IO Unit := do loop (← IO.getStdin) (← IO.getStdout)
