# Native GitHub Windows runners only. Do not install an SDK on customer machines.
param([Parameter(Mandatory = $true)][ValidateSet('X64','ARM64')][string]$Architecture)
$ErrorActionPreference = 'Stop'
if (-not $env:GITHUB_ACTIONS -or $env:RUNNER_ARCH -ne $Architecture) {
    throw 'Use a native Windows runner for Jev Vulkan builds'
}
# Installer digests from https://vulkan.lunarg.com/sdk/files.json
$version = '1.4.370.0'
$platform = 'windows'
$digest = '05b984f7279c82b5e4cee9db326ade1f759230fa07a37f5f1f486f158f3a4102'
if ($Architecture -eq 'ARM64') {
    $platform = 'warm'
    $digest = 'c74289e4589a77b37f3289dca6cda59bfbb1a0af70c359ece14b823653740e3c'
}
$name = "vulkansdk-windows-$Architecture-$version.exe"
$exe = Join-Path $env:RUNNER_TEMP $name
$root = Join-Path $env:RUNNER_TEMP 'jev-vulkan'
Invoke-WebRequest "https://sdk.lunarg.com/sdk/download/$version/$platform/$name" -OutFile $exe
if ((Get-FileHash $exe -Algorithm SHA256).Hash -ne $digest) { throw 'Vulkan SDK digest mismatch' }
$process = Start-Process $exe -ArgumentList "--root `"$root`" --accept-licenses --default-answer --confirm-command install" -PassThru -Wait
if ($process.ExitCode -ne 0) { throw "Vulkan SDK setup failed ($($process.ExitCode))" }
foreach ($file in 'Bin/glslc.exe', 'Lib/vulkan-1.lib', 'Include/vulkan/vulkan.h') {
    if (-not (Test-Path (Join-Path $root $file))) { throw "Missing Vulkan SDK component $file" }
}
"VULKAN_SDK=$root" >> $env:GITHUB_ENV
"$(Join-Path $root 'Bin')" >> $env:GITHUB_PATH
