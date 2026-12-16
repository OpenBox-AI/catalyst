# Inventory and verified removal of tasks from earlier Windows installers.
$ErrorActionPreference = 'Stop'
# The desktop supplies pipes and creates no console. Use the pipe encoding
# directly without changing the active Windows console code page.
$utf8 = [Text.UTF8Encoding]::new($false)
$writer = [IO.StreamWriter]::new([Console]::OpenStandardOutput(), $utf8)
$stage = 'connect to Windows Task Scheduler'
try {
    $reader = [IO.StreamReader]::new([Console]::OpenStandardInput(), $utf8)
    $request = $reader.ReadToEnd() | ConvertFrom-Json
    $scheduler = New-Object -ComObject Schedule.Service
    $scheduler.Connect()
    $root = $scheduler.GetFolder('\')

    function Find-Task($path) {
        try { return $root.GetTask($path) }
        catch {
            $hr = $_.Exception.GetBaseException().HResult
            if ($hr -in -2147024894, -2147024893) { return $null } # file/path not found
            throw
        }
    }
    function Revision($task) {
        $sha = [Security.Cryptography.SHA256]::Create()
        try { return [Convert]::ToBase64String($sha.ComputeHash([Text.Encoding]::UTF8.GetBytes($task.Xml))) }
        finally { $sha.Dispose() }
    }
    function Is-Account($principal, $sid) {
        if ($principal -eq $sid) { return $true }
        if (!$principal) { return $false }
        try { return [Security.Principal.NTAccount]::new($principal).Translate([Security.Principal.SecurityIdentifier]).Value -eq $sid }
        catch [Security.Principal.IdentityNotMappedException] { return $false }
    }
    function Active-Task($task) {
        return $null -ne $task -and ($task.State -in 2,4 -or $task.GetInstances(0).Count -gt 0)
    }
    function Stop-Instances($task, $path, $revision) {
        if (!(Active-Task $task)) { return }
        if ((Revision $task) -cne $revision) { throw 'The scheduled task changed before it could be stopped.' }
        try { $task.Stop(0) }
        catch { if (Active-Task (Find-Task $path)) { throw } }
        $deadline = [DateTime]::UtcNow.AddSeconds(10)
        while (Active-Task (Find-Task $path)) {
            if ([DateTime]::UtcNow -ge $deadline) { throw 'Task Scheduler still reports a running or queued instance.' }
            Start-Sleep -Milliseconds 100
        }
    }
    function Is-SetupDefinition($task, $lane) {
        $def = $task.Definition
        if ($def.Actions.Count -ne 1 -or $def.Actions.Item(1).Type -ne 0 -or
            $def.Actions.Item(1).Arguments -cne "windows-task $lane" -or
            !(Is-Account $def.Principal.UserId $sid) -or $def.Principal.LogonType -ne 3 -or $def.Principal.RunLevel -ne 0 -or
            $def.Triggers.Count -ne 1 -or $def.Triggers.Item(1).Type -ne 9 -or
            !(Is-Account $def.Triggers.Item(1).UserId $sid)) {
            return $false
        }
        return $true
    }

    $tasks = @()
    $sid = [Security.Principal.WindowsIdentity]::GetCurrent().User.Value
    if ($request.Path) {
        $stage = 'recheck the task definition'
        $task = Find-Task $request.Path
        if ($null -ne $task) {
            if ((Revision $task) -cne $request.Revision) { throw 'The task changed after the uninstall inventory. Retry Uninstall to inspect it again.' }
            $stage = 'stop the registered task'
            Stop-Instances $task $request.Path $request.Revision
            $stage = 'unregister the stopped task'
            $task = Find-Task $request.Path
            if ($null -ne $task) {
                if ((Revision $task) -cne $request.Revision) { throw 'The task definition changed while stopping it.' }
                $split = $request.Path.LastIndexOf('\')
                $folder = $root
                if ($split -gt 0) { $folder = $scheduler.GetFolder($request.Path.Substring(0, $split)) }
                try { $folder.DeleteTask($task.Name, 0) }
                catch { if ($null -ne (Find-Task $request.Path)) { throw } }
            }
            $stage = 'verify task removal'
            if ($null -ne (Find-Task $request.Path)) { throw 'Task Scheduler still reports the registration.' }
        }
    } else {
        $stage = 'list OpenBox lane tasks'
        $lanes = @('telemetry', 'gateway', 'transport', 'scanner')
        $paths = @{}
        if ($request.SetupOnly) {
            foreach ($lane in @('scanner', 'telemetry')) { $paths["\ai.openbox.$lane.$sid"] = $lane }
        } else {
            foreach ($lane in $lanes) {
                # Check the product names directly, including hidden registrations.
                # Access denied on a named task must never be interpreted as absent.
                foreach ($name in @("ai.openbox.$lane", "openbox-$lane", "OpenBox $lane")) {
                    $paths["\$name"] = $lane
                    $paths["\OpenBox\$name"] = $lane
                }
                $paths["\OpenBox\$lane"] = $lane
                $paths["\ai.openbox.$lane.$sid"] = $lane
            }
            # Also account for names qualified by a user SID or a task folder. An
            # unfamiliar spelling is reported for review and cannot be unregistered.
            foreach ($item in (ScheduledTasks\Get-ScheduledTask)) {
                $path = $item.TaskPath + $item.TaskName
                if ($path -notmatch 'openbox') { continue }
                foreach ($lane in $lanes) {
                    if ($item.TaskName -match "(?<![A-Za-z])$lane(?![A-Za-z])|openbox$lane$") { $paths[$path] = $lane }
                }
            }
        }
        foreach ($path in ($paths.Keys | Sort-Object)) {
            $stage = "inspect scheduled task $path"
            $task = Find-Task $path
            if ($null -eq $task) { continue }
            $lane = $paths[$path]
            $name = ($task.Name -replace [regex]::Escape($sid), '') -replace '[ ._-]+', ' '
            $name = $name.Trim()
            $folderPath = $path.Substring(0, $path.LastIndexOf('\') + 1)
            $inProductFolder = $folderPath -in @('\OpenBox\', "\OpenBox\$sid\")
            $inRoot = $folderPath -eq '\'
            $known = ($inRoot -or $inProductFolder) -and (
                $name -in @("ai openbox $lane", "openbox $lane", "openbox$lane") -or
                ($name -eq $lane -and $inProductFolder))
            $definition = $task.Definition
            $principal = $definition.Principal.UserId
            $owner = Is-Account $principal $sid
            $action = $null
            if ($definition.Actions.Count -eq 1 -and $definition.Actions.Item(1).Type -eq 0) { $action = $definition.Actions.Item(1) }
            $tasks += @{ Path = $path; Lane = $lane; KnownName = $known; CurrentAccount = $owner
                Executable = [string]$action.Path; Arguments = [string]$action.Arguments; Revision = (Revision $task)
                SetupTask = ($path -ieq "\ai.openbox.$lane.$sid")
                SetupDefinition = (Is-SetupDefinition $task $lane) }
        }
    }
    $response = @{ Tasks = $tasks }
} catch {
    $reason = $_.Exception.GetBaseException()
    $response = @{ Error = "$stage failed ($($reason.HResult.ToString('X8'))): $($reason.Message)" }
}
$writer.WriteLine(($response | ConvertTo-Json -Depth 4 -Compress))
$writer.Flush()
