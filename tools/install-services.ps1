#Requires -Version 5.1
<#
  install-services.ps1 — регистрация автозапуска orc и TorrServer в Планировщике заданий Windows + сетевые правила (docs/09, docs/10 §3).

  Что делает:
    1. проверяет права администратора — без них задачи SYSTEM и файрвол не настроить;
    2. читает tools/tv.env: LAN_CIDR, порты orc, путь к БД TorrServer;
    3. регистрирует задачу Планировщика orc (SYSTEM, AtStartup, без лимита времени, 3 перезапуска раз в 1 мин) и удаляет устаревшую SCM-службу sc.exe, если она осталась от старой установки (обычный CLI-бинарник без StartServiceCtrlDispatcher в sc.exe падал с ошибкой 1053);
    4. регистрирует задачу Планировщика torrserver, слушающую только интерфейс 127.0.0.1 (docs/06 §7);
    5. открывает в файрволе порты orc только для локальной подсети LAN_CIDR;
    6. параметры маршрутизации IPv4 НЕ трогает (запрет заказчика: на ПК работает VPN/прокси,
       включение IP-форвардинга ломает ему интернет); -SkipForwarding оставлен только для
       совместимости старых командных строк и ничего не делает;
    7. при ключе -Uninstall останавливает задачи/процессы, удаляет задачи, устаревшие службы и правила файрвола.

  Примеры:
    .\tools\install-services.ps1 -OrcPath C:\tv\bin\orc.exe -Config C:\tv\config\orc.config.json
    .\tools\install-services.ps1 -TorrServerPath C:\tv\bin\torrserver.exe
    .\tools\install-services.ps1 -Uninstall
#>
[CmdletBinding()]
param(
    [string]$OrcPath = '',
    [string]$Config = '',
    [string]$TorrServerPath = '',
    [string]$TorrServerDataDir = '',
    [int]$TorrServerPort = 8090,
    [switch]$Uninstall,
    [switch]$SkipForwarding,
    [switch]$DryRun
)

$ErrorActionPreference = 'Stop'
Set-StrictMode -Version Latest

$projectRoot = Split-Path $PSScriptRoot -Parent
if (-not $OrcPath) {
    $candidate = Join-Path $projectRoot 'bin\orc.exe'
    if (Test-Path -LiteralPath $candidate) { $OrcPath = $candidate } else { $OrcPath = 'C:\tv\bin\orc.exe' }
}
if (-not $Config) {
    $candidate = Join-Path $projectRoot 'config\orc.config.json'
    if (Test-Path -LiteralPath $candidate) { $Config = $candidate } else { $Config = 'C:\tv\config\orc.config.json' }
}
if (-not $TorrServerPath) {
    $candidate = Join-Path $projectRoot 'bin\torrserver.exe'
    if (Test-Path -LiteralPath $candidate) { $TorrServerPath = $candidate } else { $TorrServerPath = 'C:\tv\bin\torrserver.exe' }
}
if (-not $TorrServerDataDir) {
    $TorrServerDataDir = Join-Path $projectRoot 'data\torrserver'
}

$envFile = Join-Path $PSScriptRoot 'tv.env'
$fwRulePrefix = 'orc-tv'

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

function Get-DefaultLanCidr {
    # Если LAN_CIDR не задан в tv.env — берём подсеть активного интерфейса ПК.
    $candidate = Get-NetIPAddress -AddressFamily IPv4 -ErrorAction SilentlyContinue |
        Where-Object { $_.IPAddress -notlike '127.*' -and $_.IPAddress -notlike '169.254.*' } |
        Select-Object -First 1
    if (-not $candidate) { return '' }
    return ($candidate.IPAddress + '/' + $candidate.PrefixLength)
}

function Assert-Admin {
    $identity = [Security.Principal.WindowsIdentity]::GetCurrent()
    $principal = New-Object Security.Principal.WindowsPrincipal($identity)
    if (-not $principal.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)) {
        throw 'Скрипт требует прав администратора: задачи SYSTEM и файрвол без них не настраиваются.'
    }
}

function Invoke-Step {
    param([string]$What, [scriptblock]$Action)
    if ($DryRun) {
        Write-Output ("[dry-run] " + $What)
        return
    }
    Write-Output ("[do] " + $What)
    & $Action
}

function Remove-AutostartUnit {
    param(
        [string]$TaskName,
        [string]$ProcessName
    )
    if (Get-ScheduledTask -TaskName $TaskName -ErrorAction SilentlyContinue) {
        Stop-ScheduledTask -TaskName $TaskName -ErrorAction SilentlyContinue
        Unregister-ScheduledTask -TaskName $TaskName -Confirm:$false -ErrorAction SilentlyContinue
    }
    if ($ProcessName) {
        Get-Process -Name $ProcessName -ErrorAction SilentlyContinue |
            Stop-Process -Force -ErrorAction SilentlyContinue
    }
    if (Get-Service -Name $TaskName -ErrorAction SilentlyContinue) {
        & sc.exe stop $TaskName | Out-Null
        Start-Sleep -Seconds 1
        & sc.exe delete $TaskName | Out-Null
    }
}

function Register-AutostartTask {
    param(
        [string]$TaskName,
        [string]$ProcessName,
        [string]$Executable,
        [string]$Arguments,
        [string]$WorkingDirectory,
        [string]$Description
    )
    Remove-AutostartUnit -TaskName $TaskName -ProcessName $ProcessName
    $action = New-ScheduledTaskAction -Execute $Executable -Argument $Arguments -WorkingDirectory $WorkingDirectory
    $trigger = New-ScheduledTaskTrigger -AtStartup
    $principal = New-ScheduledTaskPrincipal -UserId 'SYSTEM' -LogonType ServiceAccount -RunLevel Highest
    $settings = New-ScheduledTaskSettingsSet `
        -AllowStartIfOnBatteries `
        -DontStopIfGoingOnBatteries `
        -StartWhenAvailable `
        -ExecutionTimeLimit ([TimeSpan]::Zero) `
        -RestartCount 3 `
        -RestartInterval (New-TimeSpan -Minutes 1) `
        -MultipleInstances IgnoreNew
    Register-ScheduledTask -TaskName $TaskName -Description $Description `
        -Action $action -Trigger $trigger -Principal $principal -Settings $settings -Force | Out-Null
    Start-ScheduledTask -TaskName $TaskName
}

Assert-Admin

$tvEnv = Read-TvEnv -Path $envFile
$lanCidr = $tvEnv['LAN_CIDR']
if (-not $lanCidr) { $lanCidr = Get-DefaultLanCidr }
if (-not $lanCidr) {
    throw 'Не удалось определить подсеть: задайте LAN_CIDR в tools\tv.env (шаблон — tools\tv.env.example).'
}
Write-Output ("Локальная подсеть для правил: " + $lanCidr)
$apiPort = $tvEnv['ORC_API_PORT']
if (-not $apiPort) { $apiPort = '8000' }
$hlsPort = $tvEnv['ORC_HLS_PORT']
if (-not $hlsPort) { $hlsPort = '8001' }
$filesPort = $tvEnv['ORC_FILES_PORT']
if (-not $filesPort) { $filesPort = '8002' }

if ($Uninstall) {
    foreach ($unit in @(
        @{ Task = 'orc';        Proc = 'orc' },
        @{ Task = 'torrserver'; Proc = 'torrserver' }
    )) {
        $tName = $unit.Task
        $pName = $unit.Proc
        Invoke-Step -What ("остановить и удалить задачу автозапуска " + $tName) -Action {
            Remove-AutostartUnit -TaskName $tName -ProcessName $pName
        }
    }
    Get-NetFirewallRule -DisplayName ($fwRulePrefix + '*') -ErrorAction SilentlyContinue | ForEach-Object {
        Invoke-Step -What ("удалить правило файрвола " + $_.DisplayName) -Action { Remove-NetFirewallRule -Name $_.Name }
    }
    Write-Output 'Задачи автозапуска и правила файрвола удалены. Маршрутизация IPv4 не менялась — проверьте net-check.ps1.'
    return
}

if (-not (Test-Path -LiteralPath $OrcPath)) {
    throw "Нет файла orc по пути $OrcPath — сначала соберите сервер: go build -o bin\orc.exe .\cmd\orc"
}
if (-not (Test-Path -LiteralPath $Config)) {
    throw "Нет конфига $Config — создайте его из config\orc.config.example.json"
}

$orcArgs = '--config "' + $Config + '"'
Invoke-Step -What 'зарегистрировать и запустить задачу автозапуска orc (SYSTEM, AtStartup)' -Action {
    Register-AutostartTask `
        -TaskName 'orc' `
        -ProcessName 'orc' `
        -Executable $OrcPath `
        -Arguments $orcArgs `
        -WorkingDirectory $projectRoot `
        -Description 'Тонкий сервер orc: торренты, файлы, HLS, сетевой контур для телевизора'
}

if (Test-Path -LiteralPath $TorrServerPath) {
    if (-not (Test-Path -LiteralPath $TorrServerDataDir)) {
        New-Item -ItemType Directory -Path $TorrServerDataDir -Force | Out-Null
    }
    $torrProc = [System.IO.Path]::GetFileNameWithoutExtension($TorrServerPath)
    $torrArgs = '--port ' + $TorrServerPort + ' --ip 127.0.0.1 -d "' + $TorrServerDataDir + '"'
    Invoke-Step -What 'зарегистрировать и запустить задачу автозапуска torrserver (только loopback)' -Action {
        Register-AutostartTask `
            -TaskName 'torrserver' `
            -ProcessName $torrProc `
            -Executable $TorrServerPath `
            -Arguments $torrArgs `
            -WorkingDirectory $TorrServerDataDir `
            -Description 'Торрент-движок для orc. Слушает только 127.0.0.1 — наружу не виден.'
    }
} else {
    Write-Warning "TorrServer не найден по пути $TorrServerPath — задача не создана, торренты будут недоступны."
}

$rules = @(
    @{ Name = 'orc-api';   Port = $apiPort;   Note = 'API и веб-морда orc' },
    @{ Name = 'orc-hls';   Port = $hlsPort;   Note = 'HLS-поток для ТВ' },
    @{ Name = 'orc-files'; Port = $filesPort; Note = 'раздача файлов с ПК (Range)' }
)
foreach ($rule in $rules) {
    Invoke-Step -What ("открыть TCP " + $rule.Port + " только для " + $lanCidr) -Action {
        Remove-NetFirewallRule -DisplayName ($fwRulePrefix + '-' + $rule.Name) -ErrorAction SilentlyContinue
        New-NetFirewallRule -DisplayName ($fwRulePrefix + '-' + $rule.Name) -Direction Inbound -Action Allow `
            -Protocol TCP -LocalPort ([int]$rule.Port) -RemoteAddress $lanCidr -Profile Private -Description $rule.Note | Out-Null
    }
}
Invoke-Step -What ("открыть DNS UDP/TCP 53 только для " + $lanCidr) -Action {
    Remove-NetFirewallRule -DisplayName ($fwRulePrefix + '-dns') -ErrorAction SilentlyContinue
    New-NetFirewallRule -DisplayName ($fwRulePrefix + '-dns') -Direction Inbound -Action Allow `
        -Protocol UDP -LocalPort 53 -RemoteAddress $lanCidr -Profile Private -Description 'DNS orc для ТВ' | Out-Null
    New-NetFirewallRule -DisplayName ($fwRulePrefix + '-dns-tcp') -Direction Inbound -Action Allow `
        -Protocol TCP -LocalPort 53 -RemoteAddress $lanCidr -Profile Private -Description 'DNS orc для ТВ (TCP)' | Out-Null
}

# --- ЗАПРЕЩЕНО ТРОГАТЬ ПАРАМЕТРЫ МАРШРУТИЗАЦИИ WINDOWS ---------------------
# Заказчик запретил когда-либо изменять:
#   * HKLM\SYSTEM\CurrentControlSet\Services\Tcpip\Parameters\IPEnableRouter
#   * Get/Set-NetIPInterface -Forwarding
#     (эквивалент: netsh interface ipv4 set interface <интерфейс> forwarding=...)
# и любые другие параметры маршрутизации и проброса трафика в системе.
#
# Почему: на ПК работает VPN/прокси-ПО (Throne и подобное). Включение
# IP-форвардинга и IPEnableRouter ломает на такой машине интернет целиком —
# провайдерское/туннельное ПО перестаёт работать. Раньше здесь форвардинг
# включался ради режима «ПК как роутер для ТВ» (сетевой контур, Спринт 6);
# этот режим отклонён. ТВ получает контент напрямую с ПК по его адресу
# (HLS, Range-раздача файлов, DNS), для основного объёма задач — 4K с
# плееров, отрендеренных на ПК, и торрентов — проброс чужого трафика не нужен.
# Поэтому установщик этих параметров НЕ КАСАЕТСЯ: ни включает, ни выключает.
# Правило проверяет харнесс tools/check-no-network-mutation.py — он падает,
# если параметры снова появятся в коде или скриптах.
#
# Переключатель -SkipForwarding оставлен только для совместимости старых
# командных строк: он ничего не делает и на маршрутизацию не влияет.
if ($SkipForwarding) {
    Write-Output 'Параметр -SkipForwarding устарел: маршрутизация Windows и так не трогается.'
}

Write-Output ''
Write-Output 'Дальше:'
Write-Output '  1. config\orc.config.json — адрес ПК, корни файлов, токен при первом запуске создастся сам.'
Write-Output '  2. На телевизоре выставьте шлюз и DNS = адрес ПК из tools\tv.env.'
Write-Output '  3. Проверка: .\tools\net-check.ps1'
Write-Output '  4. Клиент: .\tools\deploy.ps1'
