# Windows installer for Sagitta. Downloads the release zip, verifies its
# SHA-256 with Get-FileHash, installs the executable and updates the user PATH.
#requires -Version 5.1
[CmdletBinding()]
param(
    [string]$Version,
    [string]$BinDir,
    [Alias('Home')]
    [string]$DataDir,
    [string]$ArchiveDir,
    [string[]]$With
)

$ErrorActionPreference = 'Stop'

# The release packager replaces this placeholder with the tag.
$packagedVersion = '__PACKAGED_VERSION__'
if (-not $Version) { $Version = $packagedVersion }
if ($Version -notmatch '^v\d+\.\d+\.\d+$') {
    throw 'Provide -Version vMAJOR.MINOR.PATCH, or use the packaged installer.'
}

if (-not $BinDir) {
    $local = $env:LOCALAPPDATA
    if (-not $local) { $local = Join-Path $env:USERPROFILE 'AppData\Local' }
    $BinDir = Join-Path $local 'Programs\Sagitta'
}
if (-not $DataDir) {
    $appData = $env:APPDATA
    if (-not $appData) { $appData = Join-Path $env:USERPROFILE 'AppData\Roaming' }
    $DataDir = Join-Path $appData 'Sagitta'
}

$addSkills = $false
$addMcp = $false
if ($With) {
    foreach ($item in $With) {
        switch -Regex ($item) {
            '^skills$' { $addSkills = $true }
            '^mcp$' { $addMcp = $true }
            '^skills,mcp$|^mcp,skills$' { $addSkills = $true; $addMcp = $true }
            default { throw "Supported -With values are skills and mcp, got: $item" }
        }
    }
}

$claudeCli = $null
$codexCli = $null
if ($addSkills -or $addMcp) {
    $claudeCli = (Get-Command claude -ErrorAction SilentlyContinue).Source
    $codexCli = (Get-Command codex -ErrorAction SilentlyContinue).Source
    if (-not $claudeCli -and -not $codexCli) {
        throw 'Install Claude Code or Codex and put it on PATH before requesting agent components.'
    }
}

if ($env:PROCESSOR_ARCHITECTURE -eq 'ARM64' -or $env:PROCESSOR_ARCHITEW6432 -eq 'ARM64') {
    $arch = 'arm64'
} else {
    $arch = 'amd64'
}
$archive = "sagitta-$Version-windows-$arch.zip"

$work = Join-Path ([IO.Path]::GetTempPath()) ('sagitta-install-' + [guid]::NewGuid().ToString('N'))
New-Item -ItemType Directory -Path $work -Force | Out-Null
try {
    if ($ArchiveDir) {
        Copy-Item -LiteralPath (Join-Path $ArchiveDir $archive) -Destination (Join-Path $work $archive) -Force
        Copy-Item -LiteralPath (Join-Path $ArchiveDir 'SHA256SUMS') -Destination (Join-Path $work 'SHA256SUMS') -Force
    } else {
        $base = "https://github.com/tangcent/sagitta/releases/download/$Version"
        Invoke-WebRequest -Uri "$base/$archive" -OutFile (Join-Path $work $archive) -UseBasicParsing
        Invoke-WebRequest -Uri "$base/SHA256SUMS" -OutFile (Join-Path $work 'SHA256SUMS') -UseBasicParsing
    }

    $line = Get-Content -LiteralPath (Join-Path $work 'SHA256SUMS') |
        Where-Object { $_ -match "\s{2}$([regex]::Escape($archive))\s*$" } |
        Select-Object -First 1
    if (-not $line) { throw "No SHA256SUMS entry for $archive" }
    $expected = ($line -split '\s+')[0].ToLowerInvariant()
    if ($expected -notmatch '^[0-9a-f]{64}$') { throw "Invalid checksum for $archive" }
    $actual = (Get-FileHash -Algorithm SHA256 -LiteralPath (Join-Path $work $archive)).Hash.ToLowerInvariant()
    if ($actual -ne $expected) { throw "Checksum verification failed for $archive" }

    Expand-Archive -LiteralPath (Join-Path $work $archive) -DestinationPath $work -Force
    $source = Join-Path $work 'sagitta.exe'
    if (-not (Test-Path -LiteralPath $source -PathType Leaf)) {
        throw 'Archive has no Sagitta executable.'
    }
    & $source help | Out-Null

    New-Item -ItemType Directory -Path $BinDir -Force | Out-Null
    $target = Join-Path $BinDir 'sagitta.exe'
    $backup = Join-Path $work 'old-sagitta.exe'
    $hadPrevious = Test-Path -LiteralPath $target -PathType Leaf
    if ($hadPrevious) {
        Copy-Item -LiteralPath $target -Destination $backup -Force
    }
    try {
        Copy-Item -LiteralPath $source -Destination $target -Force
        $userPath = [Environment]::GetEnvironmentVariable('Path', 'User')
        if (-not $userPath) { $userPath = '' }
        $entries = $userPath -split ';' | Where-Object { $_ -ne '' }
        if (-not ($entries -contains $BinDir)) {
            $newPath = if ($userPath) { "$userPath;$BinDir" } else { $BinDir }
            [Environment]::SetEnvironmentVariable('Path', $newPath, 'User')
            Write-Host "Added $BinDir to the user PATH. Restart your shell to pick it up."
        }
    } catch {
        if ($hadPrevious) {
            Copy-Item -LiteralPath $backup -Destination $target -Force
        } else {
            Remove-Item -LiteralPath $target -Force -ErrorAction SilentlyContinue
        }
        throw
    }
    Write-Host "Sagitta $Version installed at $target."

    if ($claudeCli -and $addSkills) {
        $skillDir = Join-Path $env:USERPROFILE '.claude\skills'
        if ($env:CLAUDE_CONFIG_DIR) { $skillDir = Join-Path $env:CLAUDE_CONFIG_DIR 'skills' }
        & $target install skills --dir $skillDir
        if ($LASTEXITCODE -ne 0) { throw 'Could not install the Claude Code skill.' }
    }
    if ($codexCli -and $addSkills) {
        & $target install skills --dir (Join-Path $env:USERPROFILE '.agents\skills')
        if ($LASTEXITCODE -ne 0) { throw 'Could not install the Codex skill.' }
    }
    if ($claudeCli -and $addMcp) {
        & $claudeCli mcp add --scope user sagitta -- $target --home $DataDir mcp
        if ($LASTEXITCODE -ne 0) { throw 'Could not register the Claude Code MCP server.' }
    }
    if ($codexCli -and $addMcp) {
        & $codexCli mcp add sagitta -- $target --home $DataDir mcp
        if ($LASTEXITCODE -ne 0) { throw 'Could not register the Codex MCP server.' }
    }

    Write-Host ''
    Write-Host 'To run the background service, register the scheduled task:'
    Write-Host "  & '$target' --home '$DataDir' service install"
    Write-Host 'Then check it with: sagitta service status'
} finally {
    Remove-Item -Recurse -Force -LiteralPath $work -ErrorAction SilentlyContinue
}
