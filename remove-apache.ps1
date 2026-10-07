# Removes only the verified EDB PEM Apache installation. Run as Administrator.
# PostgreSQL, PEM files outside Apache, and phpMyAdmin are outside this scope.
$ErrorActionPreference = 'Stop'
$taskApachePath = 'C:\Program Files\edb\pem\httpd\apache'
$taskServiceName = 'PEMHTTPD-x64'
$taskResultPath = Join-Path $PSScriptRoot '.apache-removal-result.json'
$taskBackupPath = $null
try {
    $taskPrincipal = [Security.Principal.WindowsPrincipal]::new([Security.Principal.WindowsIdentity]::GetCurrent())
    if (-not $taskPrincipal.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)) {
        throw 'Administrator rights are required. Run this script from an elevated PowerShell.'
    }
    $taskResolvedPath = [IO.Path]::GetFullPath($taskApachePath)
    if ($taskResolvedPath -ne 'C:\Program Files\edb\pem\httpd\apache') { throw 'Unexpected removal path.' }
    if (Test-Path -LiteralPath $taskApachePath) {
        $taskDirectory = Get-Item -LiteralPath $taskApachePath
        if ($taskDirectory.Attributes -band [IO.FileAttributes]::ReparsePoint) { throw 'Refusing to remove a linked directory.' }
        # Check all children before copying or deleting, so no linked path escapes scope.
        $taskLinks = Get-ChildItem -LiteralPath $taskApachePath -Recurse -Force |
            Where-Object { $_.Attributes -band [IO.FileAttributes]::ReparsePoint }
        if ($taskLinks) { throw 'Refusing removal because the Apache tree contains linked paths.' }
        $taskBackupPath = Join-Path (Split-Path $taskApachePath -Parent) ('apache-preserved-' + (Get-Date -Format 'yyyyMMdd-HHmmss'))
        New-Item -ItemType Directory -Path $taskBackupPath | Out-Null
        foreach ($taskDataName in @('conf', 'htdocs', 'www', 'cgi-bin', 'logs', 'certs', 'ssl')) {
            $taskDataPath = Join-Path $taskApachePath $taskDataName
            if (Test-Path -LiteralPath $taskDataPath) {
                Copy-Item -LiteralPath $taskDataPath -Destination $taskBackupPath -Recurse -Force
            }
        }
    }
    $taskService = Get-CimInstance Win32_Service -Filter "Name='PEMHTTPD-x64'"
    if ($taskService) {
        if ($taskService.PathName -notmatch '^"?C:\\Program Files\\edb\\pem\\httpd\\apache\\bin\\httpd\.exe"?(?:\s|$)') {
            throw 'Service path does not match the verified Apache installation.'
        }
        if ($taskService.State -ne 'Stopped') {
            Stop-Service -Name $taskServiceName
            $taskController = Get-Service -Name $taskServiceName
            try { $taskController.WaitForStatus('Stopped', [TimeSpan]::FromSeconds(30)) }
            finally { $taskController.Dispose() }
        }
        & "$env:SystemRoot\System32\sc.exe" delete $taskServiceName | Out-Null
        if ($LASTEXITCODE -ne 0) { throw 'Unable to delete the Apache Windows service.' }
    }
    if (Test-Path -LiteralPath $taskApachePath) {
        # Exact absolute target verified above. No other directory is removed.
        Remove-Item -LiteralPath $taskResolvedPath -Recurse -Force
    }
    $taskRemainingService = Get-CimInstance Win32_Service -Filter "Name='PEMHTTPD-x64'"
    if ($taskRemainingService -or (Test-Path -LiteralPath $taskApachePath)) {
        throw 'Apache removal is incomplete; the service may be marked for deletion until reboot.'
    }
    @{ success = $true; removed = $taskApachePath; preserved = $taskBackupPath; time = (Get-Date).ToUniversalTime().ToString('o') } |
        ConvertTo-Json | Set-Content -LiteralPath $taskResultPath
} catch {
    @{ success = $false; error = $_.Exception.Message; preserved = $taskBackupPath; time = (Get-Date).ToUniversalTime().ToString('o') } |
        ConvertTo-Json | Set-Content -LiteralPath $taskResultPath
    exit 1
}
