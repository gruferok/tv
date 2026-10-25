#Requires -Version 5.1
<#
  diagnose.ps1 — диагностика «чёрный экран на ТВ» без догадок (docs/10 §13).

  Скрипт ТОЛЬКО ЧИТАЕТ состояние: ничего не устанавливает, не меняет правила
  брандмауэра, не трогает маршрутизацию (гейт tools/check-no-network-mutation.py).
  Он отвечает на пять вопросов по порядку:

    1. жив ли orc на ПК и слушает ли порты 8000/8001/8002;
    2. пускает ли брандмауэр Windows входящие на эти порты из локальной сети;
    3. тот ли адрес ПК указан в tools/tv.env (ORC_HOST = IP, который видит ТВ);
    4. виден ли ТВ по sdb и что за прошивка;
    5. отвечает ли orc по LAN-адресу и что клиент ТВ сам о себе сообщил
       (GET /api/v1/client-log: стадия старта, причина падения, версия сборки);
    6. какой именно .wgt собран, не устарел ли он и какой адрес orc зашит
       внутри пакета (version.json из самого .wgt, а не из исходников).

  Примеры:
    .\tools\diagnose.ps1                    # всё подряд
    .\tools\diagnose.ps1 -TvIp 192.168.0.55 # если IP не в tv.env
#>
[CmdletBinding()]
param(
    [string]$TvIp,
    [int]$SdbPort = 26101,
    [string]$WgtPath
)

$ErrorActionPreference = 'Continue'
$repoRoot = Split-Path -Parent $PSScriptRoot
$envFile = Join-Path $PSScriptRoot 'tv.env'
$problems = @()
$ok = @()

function Say([string]$Text) { Write-Output $Text }
function Good([string]$Text) { Write-Output ("  [ok]   " + $Text); $script:ok += $Text }
function Bad([string]$Text, [string]$Advice) {
    Write-Output ("  [БЕДА] " + $Text)
    if ($Advice) { Write-Output ("         → " + $Advice) }
    $script:problems += $Text
}
function Info([string]$Text) { Write-Output ("  [i]    " + $Text) }

function Read-TvEnv([string]$Path) {
    $values = @{}
    if (-not (Test-Path -LiteralPath $Path)) { return $values }
    foreach ($line in Get-Content -LiteralPath $Path -Encoding UTF8) {
        $t = $line.Trim()
        if ($t.Length -eq 0 -or $t.StartsWith('#')) { continue }
        $i = $t.IndexOf('=')
        if ($i -lt 1) { continue }
        $k = $t.Substring(0, $i).Trim()
        $v = $t.Substring($i + 1)
        $c = $v.IndexOf(' #')
        if ($c -ge 0) { $v = $v.Substring(0, $c) }
        $values[$k] = $v.Trim()
    }
    return $values
}

Say '=== orc: диагностика ТВ ==='
Say ''

# --- 1. сервер и порты ---
Say '1) Сервер orc на этом ПК'

$proc = Get-Process -Name 'orc' -ErrorAction SilentlyContinue
if ($proc) { Good ("процесс orc запущен (PID " + ($proc | Select-Object -First 1).Id + ")") }
else {
    Bad 'процесс orc не запущен' 'запустите orc: .\bin\orc.exe (или .\tools\run.ps1)'
}

$ports = @(8000, 8001, 8002)
foreach ($p in $ports) {
    $conn = $null
    $cmd = Get-Command Get-NetTCPConnection -ErrorAction SilentlyContinue
    if ($cmd) {
        $conn = Get-NetTCPConnection -LocalPort $p -State Listen -ErrorAction SilentlyContinue
    } else {
        $conn = netstat -ano | Select-String -Pattern (":" + $p + "\s")
    }
    if ($conn) { Good ("порт $p слушается") }
    else {
        Bad ("порт $p НЕ слушается") 'orc не поднялся или упал на старте — смотрите logs\orc.log'
    }
}

# --- 2. брандмауэр ---
Say ''
Say '2) Брандмауэр Windows (входящие из локальной сети)'

$fw = Get-Command Get-NetFirewallProfile -ErrorAction SilentlyContinue
if ($fw) {
    $profiles = Get-NetFirewallProfile -ErrorAction SilentlyContinue
    foreach ($pr in $profiles) {
        $state = $pr.Enabled
        if ($state -eq $false) { Info ("профиль " + $pr.Name + ": выключен") }
        else { Info ("профиль " + $pr.Name + ": включён, входящие по умолчанию = " + $pr.DefaultInboundAction) }
    }
    $rules = @()
    $rules += Get-NetFirewallRule -Direction Inbound -Enabled True -ErrorAction SilentlyContinue |
        Where-Object { $_.DisplayName -match 'orc' }
    if ($rules.Count -gt 0) {
        $names = ($rules | Select-Object -First 3 -ExpandProperty DisplayName) -join '; '
        Good ("есть правила брандмауэра для orc: " + $names)
    }
    else {
        Bad 'нет включённых входящих правил с именем orc' ('разрешите порты только для локальной сети (PowerShell от администратора):' +
            "`n         New-NetFirewallRule -DisplayName 'orc api'  -Direction Inbound -Protocol TCP -LocalPort 8000 -RemoteAddress LocalSubnet -Action Allow" +
            "`n         New-NetFirewallRule -DisplayName 'orc hls'  -Direction Inbound -Protocol TCP -LocalPort 8001 -RemoteAddress LocalSubnet -Action Allow" +
            "`n         New-NetFirewallRule -DisplayName 'orc file' -Direction Inbound -Protocol TCP -LocalPort 8002 -RemoteAddress LocalSubnet -Action Allow")
    }
    $thirdParty = @('Kaspersky', 'ESET', 'Avast', 'Dr.Web', 'NOD32', 'Bitdefender', 'Avira')
    $found = @()
    foreach ($name in $thirdParty) {
        if (Get-Process -ErrorAction SilentlyContinue | Where-Object { $_.ProcessName -match $name }) { $found += $name }
    }
    if ($found.Count -gt 0) {
        Bad ("работает сторонний антивирус/файрвол: " + ($found -join ', ')) 'добавьте orc.exe и порты 8000-8002 в его исключения (он фильтрует трафик мимо брандмауэра Windows)'
    } else { Good 'сторонних файрволов в процессах не видно' }
} else {
    Bad 'нет командлетов Get-NetFirewallProfile' 'проверьте брандмауэр вручную (Панель управления → Брандмауэр Windows)'
}

# --- 3. адрес ПК и tv.env ---
Say ''
Say '3) Адрес ПК (ORC_HOST) и tools\tv.env'

$tvEnv = Read-TvEnv $envFile
if ($tvEnv.Count -eq 0) {
    Bad 'нет tools\tv.env' 'скопируйте tools\tv.env.example в tools\tv.env и заполните ORC_HOST/TV_IP'
} else {
    $orcHost = $tvEnv['ORC_HOST']
    if (-not $TvIp) { $TvIp = $tvEnv['TV_IP'] }
    $addr = @()
    $cmdIp = Get-Command Get-NetIPAddress -ErrorAction SilentlyContinue
    if ($cmdIp) {
        $addr = Get-NetIPAddress -AddressFamily IPv4 -ErrorAction SilentlyContinue |
            Where-Object { $_.IPAddress -notlike '127.*' } |
            Select-Object -ExpandProperty IPAddress
    }
    Info ("адреса этого ПК: " + ($addr -join ', '))
    if ($orcHost) {
        if ($addr -contains $orcHost) { Good ("ORC_HOST=$orcHost действительно принадлежит этому ПК") }
        else { Bad ("ORC_HOST=$orcHost не найден среди адресов ПК") 'в tv.env указан адрес другой машины/старый DHCP-адрес — пересоберите клиент с верным ORC_HOST' }
    } else { Bad 'в tools\tv.env не задан ORC_HOST' 'без него сборка подставит неверный allow-navigation' }
}

# --- 4. ТВ ---
Say ''
Say '4) Телевизор по sdb'

if ($TvIp) {
    $hasSdb = Get-Command sdb -ErrorAction SilentlyContinue
    if (-not $hasSdb) {
        Bad 'sdb не найден в PATH' 'добавьте tools\ide\bin из Tizen Studio в PATH (docs\10 §1)'
    } else {
        & sdb connect ($TvIp + ':' + $SdbPort) 2>&1 | ForEach-Object { Info ([string]$_) }
        $devices = (& sdb devices 2>&1) -join "`n"
        if ($devices -match [regex]::Escape($TvIp)) { Good ("ТВ " + $TvIp + " подключён") }
        else { Bad ("ТВ $TvIp не в списке sdb devices") 'проверьте Dev Mode, IP и что ТВ в той же подсети' }

        $target = $TvIp + ':' + $SdbPort
        $version = (& sdb -s $target shell 0 version 2>&1) -join ' '
        if ($version) { Info ("прошивка: " + $version.Trim()) }
        $applist = (& sdb -s $target shell 0 vd_applist 2>&1) -join "`n"
        $installed = $null
        $configPath = Join-Path $repoRoot 'client\config.xml'
        if (Test-Path -LiteralPath $configPath) {
            $cfg = Get-Content -LiteralPath $configPath -Raw -Encoding UTF8
            $m = [regex]::Match($cfg, '<tizen:application\s+id="([^"]+)"')
            if ($m.Success) { $installed = $m.Groups[1].Value }
        }
        if ($installed) {
            if ($applist -match [regex]::Escape($installed)) { Good ("приложение $installed установлено на ТВ") }
            else { Bad ("приложения $installed нет в списке ТВ") 'поставьте пакет: .\tools\deploy.ps1 -Build' }
        }
        $showId = '<appId>'
        if ($installed) { $showId = $installed }
        Info ("логи приложения: sdb -s " + $target + " dlog -a " + $showId + " > tv.log")
    }
} else {
    Info 'IP телевизора не задан: укажите TV_IP в tools\tv.env или ключ -TvIp'
}

# --- проверка доступности сервера с ТВ ---
Say ''
Say '5) Дойдёт ли ТВ до сервера и что клиент уже сообщил о себе'
$apiPort = 8000
if ($tvEnv['ORC_API_PORT']) {
    $pp = 0
    if ([int]::TryParse($tvEnv['ORC_API_PORT'], [ref]$pp) -and $pp -gt 0) { $apiPort = $pp }
}
$healthHost = '127.0.0.1'
if ($tvEnv['ORC_HOST']) { $healthHost = $tvEnv['ORC_HOST'] }
$healthOk = $false
try {
    $resp = Invoke-WebRequest -Uri ('http://' + $healthHost + ':' + $apiPort + '/api/v1/health') -UseBasicParsing -TimeoutSec 5 -ErrorAction Stop
    $healthOk = $true
    Good ('health отвечает по LAN-адресу ' + $healthHost + ':' + $apiPort + ': ' + $resp.StatusCode + ' ' + $resp.Content)
} catch {
    Bad ('health не отвечает по адресу ПК (' + $healthHost + ':' + $apiPort + '): ' + $_.Exception.Message) 'сначала поднимите orc; если он работает на 127.0.0.1 — проверьте http.bind в конфиге (нужен 0.0.0.0) и брандмауэр'
}

# Журнал клиента ТВ на самом orc: телевизор присылает стадию старта и причину
# падения (POST /api/v1/client-log). Пустой журнал при установленном приложении
# — сам по себе диагноз: клиент ни разу не достучался (адрес в пакете, сеть,
# брандмауэр) либо на ТВ стоит сборка без журнала.
if ($healthOk) {
    $token = ''
    foreach ($cfgCandidate in @((Join-Path $repoRoot 'config\orc.config.json'), 'C:\tv\config\orc.config.json')) {
        if (-not $token -and (Test-Path -LiteralPath $cfgCandidate)) {
            try {
                $cfgObj = Get-Content -LiteralPath $cfgCandidate -Raw -Encoding UTF8 | ConvertFrom-Json
                if ($cfgObj.auth -and $cfgObj.auth.token) { $token = [string]$cfgObj.auth.token }
            } catch { Info ('не удалось прочитать токен из ' + $cfgCandidate + ': ' + $_.Exception.Message) }
        }
    }
    $headers = @{}
    if ($token) { $headers['Authorization'] = 'Bearer ' + $token }
    try {
        $log = Invoke-RestMethod -Uri ('http://127.0.0.1:' + $apiPort + '/api/v1/client-log') -Headers $headers -TimeoutSec 5 -ErrorAction Stop
        $entries = @($log.entries)
        if ($entries.Count -eq 0) {
            Bad 'клиент ТВ ни разу не выходил на связь с orc (журнал client-log пуст)' 'запустите приложение на ТВ. Если запускали — пакет на ТВ старый (без журнала), в нём зашит неверный адрес ПК, либо ТВ не пропускает брандмауэр: разделы 2, 3 и 6 выше'
        } else {
            $last = $entries | Select-Object -Last 1
            Good ('клиент ТВ на связи: записей ' + $entries.Count + ', последняя — стадия «' + $last.stage + '», ' + $last.time)
            Info ('  сообщение: ' + $last.message + $(if ($last.version) { ' · версия клиента ' + $last.version } else { '' }) + $(if ($last.client) { ' · с адреса ' + $last.client } else { '' }))
            $fails = @($entries | Where-Object { $_.stage -eq 'fail' -or $_.stage -eq 'home' })
            if ($fails.Count -gt 0) {
                $f = $fails | Select-Object -Last 1
                Bad ('клиент сообщал о проблемах: «' + $f.message + '» (' + $f.time + ')') 'полный текст — в панели orc (раздел «Клиент ТВ») и в журнале orc; стадия home = «Главная» не загрузилась, причина в сообщении'
            }
        }
    } catch {
        Info ('журнал клиента не прочитался: ' + $_.Exception.Message + ' (нужен токен из orc.config.json: config\orc.config.json)')
    }
}

# --- 6. пакет ---
Say ''
Say '6) Пакет .wgt'

if (-not $WgtPath) { $WgtPath = Join-Path $repoRoot 'client\dist\orc-tv.wgt' }
if (Test-Path -LiteralPath $WgtPath) {
    $wgt = Get-Item -LiteralPath $WgtPath
    Info ("файл: " + $wgt.FullName)
    Info ("собран: " + $wgt.LastWriteTime + ", размер " + [math]::Round($wgt.Length / 1KB) + " КБ")
    $clientDir = Join-Path $repoRoot 'client'
    $newest = Get-ChildItem -LiteralPath $clientDir -Recurse -File -Include *.js, *.css, *.html, *.xml -ErrorAction SilentlyContinue |
        Where-Object { $_.FullName -notmatch '[\\/]dist[\\/]' -and $_.FullName -notmatch '[\\/]node_modules[\\/]' } |
        Sort-Object LastWriteTime -Descending | Select-Object -First 1
    if ($newest -and $newest.LastWriteTime -gt $wgt.LastWriteTime) {
        Bad ("пакет старше исходников: " + $newest.Name + " изменён " + $newest.LastWriteTime) '.wgt на ТВ не содержит текущий код — пересоберите: .\tools\deploy.ps1 -Build'
    } else { Good 'пакет новее исходников' }

    # Заглядываем ВНУТРЬ пакета (.wgt — обычный zip): какой адрес orc реально
    # зашит в него при сборке. Исходники и tv.env могут быть уже исправлены,
    # а на ТВ ездит пакет со старым IP — телевизор тогда вечно крутит спиннер.
    try {
        Add-Type -AssemblyName System.IO.Compression.FileSystem -ErrorAction Stop
        $zip = [System.IO.Compression.ZipFile]::OpenRead($wgt.FullName)
        try {
            $vjEntry = $zip.Entries | Where-Object { $_.FullName -like '*version.json' } | Select-Object -First 1
            if ($vjEntry) {
                $reader = New-Object System.IO.StreamReader($vjEntry.Open())
                $vjText = $reader.ReadToEnd()
                $reader.Close()
                $vj = $vjText.TrimStart([char]0xFEFF) | ConvertFrom-Json
                $bakedPort = $vj.apiPort
                if (-not $bakedPort) { $bakedPort = 8000 }
                Info ('в пакет зашито: версия ' + $vj.version + ', адрес orc http://' + $vj.host + ':' + $bakedPort + $(if ($vj.built) { ', собрано ' + $vj.built } else { '' }) + $(if ($vj.variant) { ', вариант ' + $vj.variant } else { '' }))
                $wantHost = $tvEnv['ORC_HOST']
                if ($wantHost -and $vj.host -ne $wantHost) {
                    Bad ('в .wgt зашит адрес ' + $vj.host + ', а в tv.env сейчас ORC_HOST=' + $wantHost) 'пакет собран до правки tv.env: пересоберите и переставьте — .\tools\deploy.ps1 -Build'
                } elseif ($wantHost) {
                    Good 'адрес orc внутри пакета совпадает с ORC_HOST из tv.env'
                }
            } else {
                Bad 'в .wgt нет version.json' 'пакет собран не tools\build-client.ps1 или повреждён: пересоберите — .\tools\deploy.ps1 -Build'
            }
        } finally { $zip.Dispose() }
    } catch {
        Info ('не удалось заглянуть внутрь .wgt: ' + $_.Exception.Message)
    }
} else {
    Bad ("нет файла " + $WgtPath) 'соберите: .\tools\build-client.ps1 -Version 1.0.0'
}

# --- итог ---
Say ''
Say '=== итог ==='
if ($problems.Count -eq 0) {
    Say ("проблем не найдено (" + $ok.Count + " проверок). Если ТВ всё равно чёрный, снимите лог:")
    Say '  sdb -s <TV>:26101 dlog -a <appId> > tv.log'
    Say 'и посмотрите строки «orc boot-guard» (их печатает сторож запуска).'
} else {
    Say ("найдено проблем: " + $problems.Count)
    $i = 1
    foreach ($p in $problems) { Say ("  " + $i + ") " + $p); $i += 1 }
    Say ''
    Say 'На ТВ причина видна на экране запуска (js/boot-guard.js печатает её крупным текстом).'
    exit 1
}
