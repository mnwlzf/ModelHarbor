param([Parameter(ValueFromRemainingArguments=$true)][string[]]$GoArguments)
$ErrorActionPreference = 'Stop'
$command = Get-Command go -ErrorAction SilentlyContinue
if ($command) { $goExe = $command.Source } else { $goExe = Join-Path $env:LOCALAPPDATA 'ModelHarbor\toolchains\go\bin\go.exe' }
if (!(Test-Path -LiteralPath $goExe)) { throw 'Go is not installed. Install Go 1.24+ or place the project toolchain in %LOCALAPPDATA%\ModelHarbor\toolchains\go.' }
& $goExe @GoArguments
exit $LASTEXITCODE
