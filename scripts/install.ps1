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

    # Windows locks the executable while Sagitta runs. Stop the registered
    # service or a foreground process first, and put the service back after
    # the replacement.
    $taskPath = '\Sagitta\dev.sagitta.service'

    # schtasks writes normal failures to stderr, which the script-wide Stop
    # preference would turn into terminating errors.
    function Invoke-Schtasks([string[]]$Arguments) {
        $previous = $ErrorActionPreference
        $ErrorActionPreference = 'Continue'
        try {
            $output = & schtasks @Arguments 2>&1
            return [pscustomobject]@{ ExitCode = $LASTEXITCODE; Output = $output }
        } finally {
            $ErrorActionPreference = $previous
        }
    }

    $taskRegistered = (Invoke-Schtasks -Arguments @('/Query', '/TN', $taskPath, '/FO', 'LIST')).ExitCode -eq 0

    function Get-RunningSagitta([string]$Path) {
        $full = [IO.Path]::GetFullPath($Path)
        @(Get-CimInstance -ClassName Win32_Process -Filter "Name = 'sagitta.exe'" -ErrorAction SilentlyContinue |
            Where-Object {
                $_.ExecutablePath -and
                [IO.Path]::GetFullPath($_.ExecutablePath).Equals($full, [StringComparison]::OrdinalIgnoreCase)
            })
    }

    $wasRunning = @(Get-RunningSagitta $target).Count -gt 0
    $serviceRestarted = $false
    if ($wasRunning) {
        $interactive = $true
        try {
            if (-not [Environment]::UserInteractive -or [Console]::IsInputRedirected) {
                $interactive = $false
            }
        } catch {
            $interactive = $false
        }
        if ($interactive -and ([Environment]::GetCommandLineArgs() -contains '-NonInteractive')) {
            $interactive = $false
        }
        if (-not $interactive) {
            throw "Sagitta is running at $target. Stop it and run the installer again."
        }

        Write-Host "Sagitta is running at $target."
        $answer = Read-Host 'Close it to continue the install? [y/N]'
        if ($answer -notmatch '^(?i)y(es)?$') {
            throw 'Installation cancelled. Sagitta is still running.'
        }

        if ($taskRegistered) {
            Invoke-Schtasks -Arguments @('/End', '/TN', $taskPath) | Out-Null
        }
        $deadline = (Get-Date).AddSeconds(10)
        while ((Get-Date) -lt $deadline -and @(Get-RunningSagitta $target).Count -gt 0) {
            Start-Sleep -Milliseconds 250
        }
        foreach ($process in @(Get-RunningSagitta $target)) {
            Stop-Process -Id $process.ProcessId -Force -ErrorAction SilentlyContinue
        }
        # Wait until Windows releases the executable so it can be replaced.
        $deadline = (Get-Date).AddSeconds(10)
        while ($true) {
            try {
                $stream = [IO.File]::Open($target, [IO.FileMode]::Open, [IO.FileAccess]::ReadWrite, [IO.FileShare]::None)
                $stream.Close()
                break
            } catch {
                if ((Get-Date) -ge $deadline) {
                    throw "Sagitta still holds $target. Close it and run the installer again."
                }
                Start-Sleep -Milliseconds 250
            }
        }
    }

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
            $env:Path = "$env:Path;$BinDir"
            Write-Host "Added $BinDir to the user PATH."
            Write-Host 'Open a new terminal to pick it up, or refresh this one:'
            Write-Host '  $env:Path = [Environment]::GetEnvironmentVariable("Path","Machine") + ";" + [Environment]::GetEnvironmentVariable("Path","User")'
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

    if ($wasRunning) {
        if ($taskRegistered) {
            $restart = Invoke-Schtasks -Arguments @('/Run', '/TN', $taskPath)
            if ($restart.ExitCode -eq 0) {
                Write-Host 'The Sagitta background service was restarted.'
                $serviceRestarted = $true
            } else {
                Write-Warning "Could not restart the Sagitta background service: $($restart.Output -join ' ')"
            }
        } else {
            Write-Host 'Sagitta was running as a foreground process. Start it again when you are ready.'
        }
    }

    if ($addSkills) {
        & $target install skills
        if ($LASTEXITCODE -ne 0) { throw 'Could not install the Sagitta skill.' }
    }
    if ($claudeCli -and $addMcp) {
        & $claudeCli mcp add --scope user sagitta -- $target --home $DataDir mcp
        if ($LASTEXITCODE -ne 0) { throw 'Could not register the Claude Code MCP server.' }
    }
    if ($codexCli -and $addMcp) {
        & $codexCli mcp add sagitta -- $target --home $DataDir mcp
        if ($LASTEXITCODE -ne 0) { throw 'Could not register the Codex MCP server.' }
    }

    if (-not $serviceRestarted) {
        Write-Host ''
        Write-Host 'To run the background service, register the scheduled task:'
        Write-Host "  & '$target' --home '$DataDir' service install"
        Write-Host 'Then check it with: sagitta service status'
    }
} finally {
    Remove-Item -Recurse -Force -LiteralPath $work -ErrorAction SilentlyContinue
}
