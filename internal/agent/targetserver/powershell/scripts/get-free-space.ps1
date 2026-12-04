param($Params)
# DriveInfo reports the space available to this account on the drive that holds the path; folders
# mounted from other volumes are not considered.
$root = [IO.Path]::GetPathRoot($Params.path)
$drive = New-Object IO.DriveInfo $root
@{ freeBytes = [string]$drive.AvailableFreeSpace }
