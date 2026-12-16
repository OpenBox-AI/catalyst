package laneservice

// This is a constant program, never a template. Structured request data is read
// from stdin and is passed directly to Task Scheduler COM methods. No script,
// executable path, credential, or argument supplied by a caller is evaluated.
const taskSchedulerScript = `
$ErrorActionPreference = 'Stop'
$utf8 = [System.Text.UTF8Encoding]::new($false, $true)
$output = [IO.StreamWriter]::new([Console]::OpenStandardOutput(), $utf8)
function Reply($state) {
 $output.Write(($state | ConvertTo-Json -Compress -Depth 5))
 $output.Flush()
}
function FindTask {
 try { return $folder.GetTask($r.name) }
 catch {
  $e = $_.Exception
  while ($null -ne $e) {
   if ($e.HResult -eq -2147024894) { return $null }
   $e = $e.InnerException
  }
  throw
 }
}
function Snapshot($task) {
 if ($null -eq $task) { return @{name=$r.name;exists=$false;enabled=$false;running=$false} }
 return @{name=$r.name;exists=$true;last_result=[long]$task.LastTaskResult;xml=$task.Xml;dacl=$task.GetSecurityDescriptor(4);enabled=[bool]$task.Enabled;running=($task.GetInstances(0).Count -gt 0)}
}
function StopInstances($task) {
 if ($task.GetInstances(0).Count -gt 0) { $task.Stop(0) }
 $deadline = [DateTime]::UtcNow.AddSeconds(30)
 while ($task.GetInstances(0).Count -gt 0) {
  if ([DateTime]::UtcNow -ge $deadline) { throw 'Task did not stop before timeout' }
  Start-Sleep -Milliseconds 100
 }
}
function Quiesce($task) {
 if ($null -eq $task) { return }
 $task.Enabled = $false
 StopInstances $task
}
# Enabling/disabling a registration changes only the task-wide Enabled field.
# Compare against the revision verified by the caller, throughout that change.
function DefinitionWithoutEnabled([string]$xml) {
 $doc = [System.Xml.XmlDocument]::new()
 $doc.XmlResolver = $null
 $doc.LoadXml($xml)
 $ns = [System.Xml.XmlNamespaceManager]::new($doc.NameTable)
 $ns.AddNamespace('t','http://schemas.microsoft.com/windows/2004/02/mit/task')
 $enabled = $doc.SelectSingleNode('/t:Task/t:Settings/t:Enabled',$ns)
 if ($null -ne $enabled) { $null = $enabled.ParentNode.RemoveChild($enabled) }
 return $doc.OuterXml
}
function CheckedTask {
 $live = FindTask
 if (($null -eq $live) -or ((DefinitionWithoutEnabled $live.Xml) -cne $revision) -or
     ($live.GetSecurityDescriptor(4) -cne $r.expected_dacl)) { throw 'Task changed during scheduler operation' }
 return $live
}
function RunVerified {
 $live = CheckedTask
 $null = $live.Run($null)
 $deadline = [DateTime]::UtcNow.AddSeconds(5)
 do {
  $live = CheckedTask
  if ($live.GetInstances(0).Count -gt 0) { return }
  if ([DateTime]::UtcNow -ge $deadline) { throw 'Task did not start before timeout' }
  Start-Sleep -Milliseconds 100
 } while ($true)
}
# EnginePID is the task engine. The action is either that process or its
# child; the exact lane descriptor argument disambiguates its other tasks.
function Observe($task) {
 $result = Snapshot $task
 if (-not $result.enabled -or -not $result.running) { return $result }
 $instances = $task.GetInstances(0)
 $filters = @()
 for ($i = 1; $i -le $instances.Count; $i++) {
  $pidValue = [uint32]$instances.Item($i).EnginePID
  if ($pidValue -gt 0) { $filters += "ProcessId = $pidValue OR ParentProcessId = $pidValue" }
 }
 if ($filters.Count -eq 0) { return $result }
 $suffix = ' ' + $r.arguments
 $matching = @(Get-CimInstance -ClassName Win32_Process -Filter ($filters -join ' OR ') | Where-Object {
  $null -ne $_.CommandLine -and $_.CommandLine.EndsWith($suffix,[StringComparison]::OrdinalIgnoreCase)
 })
 if ($matching.Count -ne 1) { return $result }
 $process = $matching[0]
 $processID = [uint32]$process.ProcessId
 $result.process_id = $processID
 if ($process.ExecutablePath -ine $r.executable) { return $result }
 $result.image_at_expected_path = $true
 if ($r.listen_port) {
  $result.listening = @(Get-NetTCPConnection -State Listen -OwningProcess $processID -LocalAddress $r.listen_host -LocalPort ([uint16]$r.listen_port) -ErrorAction SilentlyContinue).Count -gt 0
 }
 return $result
}
$stage = 'request'
try {
 $inputReader = [IO.StreamReader]::new([Console]::OpenStandardInput(), $utf8, $false)
 $r = $inputReader.ReadToEnd() | ConvertFrom-Json
 $sid = [System.Security.Principal.WindowsIdentity]::GetCurrent().User.Value
 if ($sid -cne $r.sid) { throw 'Task account changed' }
 $stage = 'scheduler connection'
 $scheduler = New-Object -ComObject 'Schedule.Service'
 $scheduler.Connect()
 $folder = $scheduler.GetFolder('\')
 $stage = 'scheduler operation'
 if ($r.op -eq 'prepare') {
  $definition = $scheduler.NewTask(0)
  $definition.XmlText = $r.xml
  Reply @{name=$r.name;exists=$false;xml=$definition.XmlText;enabled=$false;running=$false}
  exit 0
 }
 $task = FindTask
 if ($r.op -eq 'query') { Reply (Snapshot $task); exit 0 }
 if (($null -ne $task) -ne [bool]$r.expected_exists) { throw 'Task existence changed' }
 if ($null -ne $task) {
  if (($task.Xml -cne $r.expected_xml) -or ($task.GetSecurityDescriptor(4) -cne $r.expected_dacl)) { throw 'Task definition or permissions changed' }
  $revision = DefinitionWithoutEnabled $r.expected_xml
 }
 $stage = 'scheduler ' + $r.op
 if ($r.op -eq 'observe') {
  Reply (Observe $task)
  exit 0
 } elseif ($r.op -eq 'stop') {
  Quiesce $task
 } elseif ($r.op -eq 'delete') {
  Quiesce $task
  if ($null -ne $task) { $null = CheckedTask; $folder.DeleteTask($r.name,0) }
  $task = $null
 } elseif ($r.op -eq 'restart') {
  if (($null -eq $task) -or (-not $task.Enabled)) { throw 'Cannot restart missing or disabled task' }
  StopInstances $task
  RunVerified
 } elseif ($r.op -eq 'resume') {
  if ($null -eq $task) { throw 'Cannot resume missing task' }
  if (-not $r.running) { Quiesce $task }
  $task.Enabled = [bool]$r.enabled
  if ($r.running -and ($task.GetInstances(0).Count -eq 0)) {
   if (-not $r.enabled) { $task.Enabled = $true }
   RunVerified
   if (-not $r.enabled) { $task.Enabled = $false }
  }
 } elseif ($r.op -eq 'upgrade') {
  if ($null -eq $task -or [bool]$task.Enabled -ne [bool]$r.enabled) { throw 'Task enablement changed before upgrade' }
  if ($r.stop_active) {
   StopInstances $task
  } elseif ($task.GetInstances(0).Count -gt 0) {
   throw 'Task began running before upgrade'
  }
  $definition = $scheduler.NewTask(0)
  $definition.XmlText = $r.xml
  $definition.Settings.Enabled = [bool]$r.enabled
  # UPDATE | DONT_ADD_PRINCIPAL_ACE | IGNORE_REGISTRATION_TRIGGERS.
  $live = CheckedTask
  if ([bool]$live.Enabled -ne [bool]$r.enabled) { throw 'Task enablement changed during upgrade' }
  if ($live.GetInstances(0).Count -gt 0) { throw 'Task began running during upgrade' }
  $task = $folder.RegisterTaskDefinition($r.name,$definition,52,$r.sid,$null,3,$r.dacl)
 } elseif ($r.op -eq 'register') {
  Quiesce $task
  $definition = $scheduler.NewTask(0)
  $definition.XmlText = $r.xml
  $definition.Settings.Enabled = $false
  # CREATE or UPDATE with DONT_ADD_PRINCIPAL_ACE. The account already has full access.
  $flags = if ($r.expected_exists) { 4 + 16 } else { 2 + 16 }
  if ($null -ne $task) { $null = CheckedTask }
  $task = $folder.RegisterTaskDefinition($r.name,$definition,$flags,$r.sid,$null,3,$r.dacl)
 } else { throw 'Unknown task operation' }
 Reply (Snapshot (FindTask))
} catch {
 # COM messages can include caller data. Return only a stable error and code.
 Reply @{name=$r.name;error=($stage + ' failed (HRESULT ' + $_.Exception.HResult.ToString('X8') + ')')}
}
`
