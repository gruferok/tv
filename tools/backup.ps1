#Requires -Version 5.1
<#
  backup.ps1 — резервная копия конфигов и базы orc (docs/10 §7, Sprint 1).

  Что делает:
    1. читает BACKUP_DIR из tools/tv.env (по умолчанию — подкаталог backups рядом с конфигом);
    2. складывает config, data (SQLite + постеры) и хвост логов в один zip;
    3. снимок SQLite делает через `VACUUM INTO` (bin\sqlite3.exe), если он есть:
       копия файла .db при живом WAL теряет подтверждённые записи;
    4. исключает из архива кэш HLS и торрент-кэш — они восстанавливаются сами;
    5. сначала собирает и проверяет временный архив, затем атомарно заменяет им
       tv-<дата>.zip (сбой не должен уничтожать прошлый бэкап);
    6. удаляет старые архивы, оставляя последние 8;
    7. проверяет, что архив читается, и пишет отчёт в консоль.

  Примеры:
    .\tools\backup.ps1
    .\tools\backup.ps1 -Config C:\tv\config -Data C:\tv\data -Destination D:\Backups -Keep 12
#>
[CmdletBinding()]
param(
    [string]$Config = '',
    [string]$Data = '',
    [string]$Logs = '',
    [string]$Destination,
    [int]$Keep = 8,
    [switch]$DryRun
)

$ErrorActionPreference = 'Stop'
Set-StrictMode -Version Latest

$projectRoot = Split-Path $PSScriptRoot -Parent
if (-not $Config) {
    $candidate = Join-Path $projectRoot 'config'
    if (Test-Path -LiteralPath $candidate) { $Config = $candidate } else { $Config = 'C:\tv\config' }
}
if (-not $Data) {
    $candidate = Join-Path $projectRoot 'data'
    if (Test-Path -LiteralPath $candidate) { $Data = $candidate } else { $Data = 'C:\tv\data' }
}
if (-not $Logs) {
    $candidate = Join-Path $projectRoot 'logs'
    if (Test-Path -LiteralPath $candidate) { $Logs = $candidate } else { $Logs = 'C:\tv\logs' }
}

$envFile = Join-Path $PSScriptRoot 'tv.env'

function Read-TvEnv {
    param([string]$Path)
    $values = @{}
    if (-not (Test-Path -LiteralPath $Path)) { return $values }
    foreach ($line in Get-Content -LiteralPath $Path -Encoding UTF8) {
        $trimmed = $line.Trim()
        if ($trimmed.Length -eq 0 -or $trimmed.StartsWith('#')) { continue }
        $idx = $trimmed.IndexOf('=')
        if ($idx -lt 1) { continue }
        $values[$trimmed.Substring(0, $idx).Trim()] = $trimmed.Substring($idx + 1).Trim()
    }
    return $values
}

$tvEnv = Read-TvEnv -Path $envFile
if (-not $Destination) {
    $Destination = $tvEnv['BACKUP_DIR']
}
if (-not $Destination) {
    $Destination = Join-Path (Split-Path -Parent $Config) 'backups'
}
if (-not (Test-Path -LiteralPath $Destination)) {
    if ($DryRun) {
        Write-Output ("[dry-run] создать каталог " + $Destination)
    } else {
        New-Item -ItemType Directory -Path $Destination -Force | Out-Null
    }
}

$needed = @(@($Config, $Data) | Where-Object { Test-Path -LiteralPath $_ })
if ($needed.Count -eq 0) {
    throw "Нечего копировать: нет ни $Config, ни $Data. Проверьте пути (docs\10 §7)."
}

# Собираем список того, что кладём в архив: конфиги, БД, постеры, последние логи.
$stageRoot = Join-Path $env:TEMP ('orc-backup-' + (Get-Date).ToString('yyyyMMddHHmmss'))
New-Item -ItemType Directory -Path $stageRoot -Force | Out-Null

if ($DryRun) {
    Write-Output ('[dry-run] архив будет собран в ' + $Destination)
    Write-Output ('[dry-run] источники: ' + ($needed -join ', '))
    return
}

Copy-Item -LiteralPath $Config -Destination (Join-Path $stageRoot 'config') -Recurse -Force -ErrorAction SilentlyContinue
$stageData = Join-Path $stageRoot 'data'
New-Item -ItemType Directory -Path $stageData -Force | Out-Null
$dbPath = Join-Path $Data 'library.db'
$dbSnapshotted = $false
if (Test-Path -LiteralPath $dbPath) {
    $sqliteExe = Join-Path $projectRoot 'bin\sqlite3.exe'
    if (Test-Path -LiteralPath $sqliteExe) {
        # VACUUM INTO читает базу через SQLite, включая журнал WAL, поэтому в
        # снимке есть все подтверждённые записи (docs/06 §4).
        $snapshot = (Join-Path $stageData 'library.db').Replace("'", "''")
        & $sqliteExe $dbPath ("VACUUM INTO '" + $snapshot + "'")
        if ($LASTEXITCODE -ne 0) {
            throw ("sqlite3 VACUUM INTO завершился с кодом " + $LASTEXITCODE + ". Бэкап не создан.")
        }
        $dbSnapshotted = $true
    } else {
        Write-Warning 'bin\sqlite3.exe не найден: копирую library.db вместе с -wal/-shm. Для живой базы такой снимок может быть неконсистентным.'
    }
}
if (Test-Path -LiteralPath $Data) {
    Get-ChildItem -LiteralPath $Data -Force | Where-Object {
        $_.Name -ne 'cache' -and -not ($dbSnapshotted -and $_.Name.StartsWith('library.db'))
    } | ForEach-Object {
        Copy-Item -LiteralPath $_.FullName -Destination $stageData -Recurse -Force
    }
}
if (Test-Path -LiteralPath $Logs) {
    New-Item -ItemType Directory -Path (Join-Path $stageRoot 'logs') -Force | Out-Null
    Get-ChildItem -LiteralPath $Logs -Filter '*.log' -File -ErrorAction SilentlyContinue |
        Sort-Object LastWriteTime -Descending | Select-Object -First 7 | ForEach-Object {
            Copy-Item -LiteralPath $_.FullName -Destination (Join-Path $stageRoot 'logs') -Force
        }
}

$stamp = (Get-Date).ToString('yyyy-MM-dd')
$zipPath = Join-Path $Destination ('tv-' + $stamp + '.zip')
# Собираем во временный файл и проверяем его ДО замены: раньше прошлый архив
# удалялся заранее, и сбой Compress-Archive оставлял день без бэкапа.
$tmpZip = $zipPath + '.tmp'
if (Test-Path -LiteralPath $tmpZip) { Remove-Item -LiteralPath $tmpZip -Force }
Compress-Archive -Path (Join-Path $stageRoot '*') -DestinationPath $tmpZip -CompressionLevel Optimal
Remove-Item -LiteralPath $stageRoot -Recurse -Force

# Проверка читаемости архива: битый бэкап хуже отсутствующего.
Add-Type -AssemblyName System.IO.Compression.FileSystem
$zip = [System.IO.Compression.ZipFile]::OpenRead($tmpZip)
$entries = $zip.Entries.Count
$zip.Dispose()
if ($entries -lt 1) {
    Remove-Item -LiteralPath $tmpZip -Force -ErrorAction SilentlyContinue
    throw 'Архив пустой — проверьте пути config/data.'
}
Move-Item -LiteralPath $tmpZip -Destination $zipPath -Force

$old = Get-ChildItem -LiteralPath $Destination -Filter 'tv-*.zip' -File |
    Sort-Object LastWriteTime -Descending | Select-Object -Skip $Keep
foreach ($file in $old) { Remove-Item -LiteralPath $file.FullName -Force }

$sizeMb = [Math]::Round((Get-Item -LiteralPath $zipPath).Length / 1MB, 2)
Write-Output ("Бэкап: " + $zipPath + " (" + $sizeMb + " МБ, файлов в архиве " + $entries + ")")
$backupsCount = @(Get-ChildItem -LiteralPath $Destination -Filter 'tv-*.zip' -File).Count
Write-Output ("Хранится версий: " + [Math]::Min($Keep, $backupsCount))
