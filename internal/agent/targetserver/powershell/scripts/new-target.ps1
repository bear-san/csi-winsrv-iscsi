param($Params)
if (Find-CsiTarget $Params.name) {
    Stop-CsiOperation 'AlreadyExists' "target $($Params.name) already exists"
}
New-IscsiServerTarget -TargetName $Params.name | Out-Null
try {
    # New-IscsiServerTarget cannot set a description, and a target without one would look unmanaged forever.
    Set-IscsiServerTarget -TargetName $Params.name -Description $Params.description | Out-Null
}
catch {
    Remove-IscsiServerTarget -TargetName $Params.name -ErrorAction SilentlyContinue
    throw
}
ConvertTo-CsiTarget (Find-CsiTarget $Params.name)
