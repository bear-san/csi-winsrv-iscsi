$ErrorActionPreference = 'Stop'
# Progress records would otherwise be serialized to stderr and slow every call.
$ProgressPreference = 'SilentlyContinue'
# Without -ComputerName every IscsiTarget cmdlet spends about 5 s before connecting to the local provider,
# which pushed CreateVolume past the sidecar timeout (Design Doc §16.1 V7).
$PSDefaultParameterValues['*-IscsiServerTarget:ComputerName'] = 'localhost'
$PSDefaultParameterValues['*-IscsiVirtualDisk*:ComputerName'] = 'localhost'
$PSDefaultParameterValues['*-IscsiTargetServerSetting:ComputerName'] = 'localhost'
$script:CsiFailureCode = $null

function Stop-CsiOperation([string]$Code, [string]$Message) {
    # A code chosen here lets the agent classify failures without parsing localized cmdlet messages.
    $script:CsiFailureCode = $Code
    throw $Message
}

function Write-CsiResult($Envelope) {
    $json = ConvertTo-Json -InputObject $Envelope -Depth 8 -Compress
    # Base64 keeps the result intact regardless of the console code page.
    $encoded = [Convert]::ToBase64String([Text.Encoding]::UTF8.GetBytes($json))
    [Console]::Out.WriteLine('##CSI-WINSRV-ISCSI-RESULT##' + $encoded)
}

function ConvertTo-CsiVirtualDisk($Disk) {
    [pscustomobject]@{
        path        = [string]$Disk.Path
        # A string avoids precision loss for UInt64 in JSON.
        sizeBytes   = [string]$Disk.Size
        description = [string]$Disk.Description
        diskType    = [string]$Disk.DiskType
    }
}

function ConvertTo-CsiTarget($Target) {
    [pscustomobject]@{
        name         = [string]$Target.TargetName
        iqn          = [string]$Target.TargetIqn
        description  = [string]$Target.Description
        initiatorIds = @($Target.InitiatorIds | Where-Object { $_ } | ForEach-Object {
                [pscustomobject]@{ method = [string]$_.Method; value = [string]$_.Value }
            })
        lunMappings  = @($Target.LunMappings | Where-Object { $_ } | ForEach-Object {
                [pscustomobject]@{ path = [string]$_.Path; lun = [int]$_.Lun }
            })
        connected    = ([string]$Target.Status -eq 'Connected')
        # V17: assumes these properties report the switches set by Set-IscsiServerTarget.
        chapEnabled        = [bool]$Target.EnableChap
        reverseChapEnabled = [bool]$Target.EnableReverseChap
    }
}

# Listing and filtering avoids depending on how Get-* cmdlets report a missing object.
function Find-CsiVirtualDisk([string]$Path) {
    @(Get-IscsiVirtualDisk) | Where-Object { $_.Path -eq $Path } | Select-Object -First 1
}

function Find-CsiTarget([string]$Name) {
    @(Get-IscsiServerTarget) | Where-Object { $_.TargetName -eq $Name } | Select-Object -First 1
}

function Invoke-CsiOperation([scriptblock]$Body) {
    try {
        # Parameters arrive as Base64 on stdin so that request values are never part of the script text.
        $raw = [Console]::In.ReadToEnd().Trim()
        $params = $null
        if ($raw) {
            $params = [Text.Encoding]::UTF8.GetString([Convert]::FromBase64String($raw)) | ConvertFrom-Json
        }
        $result = & $Body $params
        Write-CsiResult @{ ok = $true; result = $result }
    }
    catch {
        $code = if ($script:CsiFailureCode) { $script:CsiFailureCode } else { 'Internal' }
        Write-CsiResult @{ ok = $false; code = $code; message = $_.Exception.Message }
    }
}
