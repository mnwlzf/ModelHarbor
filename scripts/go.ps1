$ErrorActionPreference = 'Stop'
# 统一 Go 入口：优先 PATH，其次项目工具链目录（NFR-OPS-002）。
$command = Get-Command go -ErrorAction SilentlyContinue
if ($command) { $goExe = $command.Source } else { $goExe = Join-Path $env:LOCALAPPDATA 'ModelHarbor\toolchains\go\bin\go.exe' }
if (!(Test-Path -LiteralPath $goExe)) {
    throw 'Go is not installed. Install Go 1.24+ or place the project toolchain in %LOCALAPPDATA%\ModelHarbor\toolchains\go.'
}
& $goExe @args
exit $LASTEXITCODE

