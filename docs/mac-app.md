# Tara on macOS

## To try by hand

Run these from the repository root and quit any running Tara first (menu bar icon,
then Quit).

1. **Notification from the ad-hoc signed app.** Build, show the test notification,
   then rebuild with another version and show it again:

   ```sh
   (cd macos && sh scripts/make-app.sh v0.0.1)
   open -W -n macos/.build/app/Tara.app --args --test-notification
   ```

   Look for the permission alert for Tara (only the first time) and then one
   notification titled `Tara` with the text `Tara test notification` in the
   top-right corner or Notification Centre. If the alert does not appear, check
   System Settings > Notifications > Tara. Then rebuild and run again:

   ```sh
   (cd macos && sh scripts/make-app.sh v0.0.2)
   open -W -n macos/.build/app/Tara.app --args --test-notification
   ```

   Look for the same notification again and for the permission still being
   allowed in System Settings > Notifications > Tara, without a new prompt.

   Write down: notification shown: ____; permission kept after rebuild: ____.

2. **Start at login.** The trial below removes the LaunchAgent plist and resets
   the remembered flag. Save both first, whether or not the plist exists, and
   write down the printed backup path. Set `BACKUP_DIR` in each later block to
   that path, because logging out closes Terminal and drops shell variables. Do
   not continue if the backup fails:

   ```sh
   backup_start_at_login() {
       BACKUP_DIR="$(mktemp -d)" || return 1
       local plist="$HOME/Library/LaunchAgents/com.empireshq.tara.launchagent.plist"
       if [ -f "$plist" ]; then
           cp "$plist" "$BACKUP_DIR/launchagent.plist" || return 1
       else
           touch "$BACKUP_DIR/no-launchagent" || return 1
       fi
       local value
       if value="$(defaults read com.empireshq.tara tara.startAtLoginRegistered 2>/dev/null)"; then
           case "$value" in
               0|1|true|TRUE|false|FALSE|yes|YES|no|NO)
                   printf '%s\n' "$value" > "$BACKUP_DIR/startAtLoginRegistered" || return 1 ;;
               *)
                   echo "Backup failed: unexpected start-at-login flag." >&2
                   return 1 ;;
           esac
       else
           local read_status=$?
           if [ "$read_status" -eq 1 ]; then
               touch "$BACKUP_DIR/no-startAtLoginRegistered" || return 1
           else
               echo "Backup failed: reading the start-at-login flag exited $read_status." >&2
               return 1
           fi
       fi
       touch "$BACKUP_DIR/ready" || return 1
       printf 'Backup directory: %s\n' "$BACKUP_DIR"
   }
   backup_start_at_login || echo "Backup failed; stop here." >&2
   ```

   First register from the build folder:

   ```sh
   BACKUP_DIR="/path/printed-for-the-backup"
   if [ -n "$BACKUP_DIR" ] && [ -f "$BACKUP_DIR/ready" ]; then
       rm -f ~/Library/LaunchAgents/com.empireshq.tara.launchagent.plist
       defaults delete com.empireshq.tara tara.startAtLoginRegistered 2>/dev/null || true
       open macos/.build/app/Tara.app
       sleep 1
       cat ~/Library/LaunchAgents/com.empireshq.tara.launchagent.plist
   else
       echo "Backup missing; stop here." >&2
   fi
   ```

   Look for `RunAtLoad` true, `ProgramArguments` naming
   `macos/.build/app/Tara.app/Contents/MacOS/Tara`, and
   `AssociatedBundleIdentifiers` containing `com.empireshq.tara`. Quit Tara, log
   out and log in. Look for the Tara menu bar icon, or run `pgrep -x Tara` and
   check that it prints a process id. In System Settings > General > Login Items
   & Extensions, look for Tara, not `open`.

   Quit Tara, then copy the app under the Homebrew prefix in the Cellar layout.
   The trial gets its own new directory; write down the printed trial path so
   cleanup after logging back in removes only that directory:

   ```sh
   BREW_PREFIX="$(brew --prefix)" && test -n "$BREW_PREFIX" && test -d "$BREW_PREFIX" && \
   TRIAL="$(mktemp -d "$BREW_PREFIX/tara-trial.XXXXXX")" && \
   mkdir -p "$TRIAL/Cellar/tara-broker/0.0.1" "$TRIAL/opt" && \
   cp -R macos/.build/app/Tara.app "$TRIAL/Cellar/tara-broker/0.0.1/Tara.app" && \
   ln -s "$TRIAL/Cellar/tara-broker/0.0.1" "$TRIAL/opt/tara-broker" && \
   printf 'Trial directory: %s\n' "$TRIAL"
   ```

   Reset the registration, then register from the new trial copy:

   ```sh
   BACKUP_DIR="/path/printed-for-the-backup"
   if [ -n "$BACKUP_DIR" ] && [ -f "$BACKUP_DIR/ready" ]; then
       rm -f ~/Library/LaunchAgents/com.empireshq.tara.launchagent.plist
       defaults delete com.empireshq.tara tara.startAtLoginRegistered 2>/dev/null || true
       open "$TRIAL/Cellar/tara-broker/0.0.1/Tara.app"
       sleep 1
       cat ~/Library/LaunchAgents/com.empireshq.tara.launchagent.plist
   else
       echo "Backup missing; stop here." >&2
   fi
   ```

   Look for `ProgramArguments` naming
   `$TRIAL/opt/tara-broker/Tara.app/Contents/MacOS/Tara`, not the Cellar path,
   and `AssociatedBundleIdentifiers` containing `com.empireshq.tara`. Quit Tara,
   log out and log in. Again look for the menu bar icon or run `pgrep -x Tara`,
   and check that System Settings > General > Login Items & Extensions shows
   Tara.

   Write down: started after login from the build copy: ____; started after login
   from the Homebrew-prefix copy: ____; trial directory: ____.

## Remove the LaunchAgent

```sh
launchctl bootout gui/$(id -u)/com.empireshq.tara.launchagent 2>/dev/null || true
rm -f ~/Library/LaunchAgents/com.empireshq.tara.launchagent.plist
```

Opening or updating Tara after this keeps start at login off, because the app
remembers its first registration in UserDefaults.

## Turn start at login on again

Quit Tara from its menu bar icon first. If you disabled it in System Settings,
enable it there again, or run the `launchctl enable` line below. Reset the
remembered flag, remove any old plist, then open the installed app once and
check that the plist was recreated:

```sh
launchctl enable gui/$(id -u)/com.empireshq.tara.launchagent 2>/dev/null || true
rm -f ~/Library/LaunchAgents/com.empireshq.tara.launchagent.plist
defaults delete com.empireshq.tara tara.startAtLoginRegistered 2>/dev/null || true
open /absolute/path/to/Tara.app
sleep 1
cat ~/Library/LaunchAgents/com.empireshq.tara.launchagent.plist
```

The next launch writes the plist again because the remembered flag is gone. If
no plist appears, Tara was still running during the reset or the path was not
the installed `.app` bundle.

## Clean up after the trial

Quit Tara from its menu bar icon first. Set `TRIAL` to the path you wrote down
from the Homebrew-prefix trial, or leave it empty if you skipped that trial.
This removes the trial registration and leaves the backup in place for the next
step:

```sh
BACKUP_DIR="/path/printed-for-the-backup"
if [ -n "$BACKUP_DIR" ] && [ -f "$BACKUP_DIR/ready" ]; then
    launchctl bootout gui/$(id -u)/com.empireshq.tara.launchagent 2>/dev/null || true
    rm -f ~/Library/LaunchAgents/com.empireshq.tara.launchagent.plist
    defaults delete com.empireshq.tara tara.startAtLoginRegistered 2>/dev/null || true
    TRIAL="/path/printed-for-the-trial"
    [ -z "$TRIAL" ] || rm -rf "$TRIAL"
    rm -rf macos/.build/app
    rm -f "$HOME/Library/Application Support/Tara/instance.lock"
else
    echo "Backup missing; stop here." >&2
fi
```

Restore the start-at-login state from the backup. Set `BACKUP_DIR` to the path
you wrote down. If no plist existed before the trial, it stays absent. The
backup directory is deleted only after every restore command succeeded; if a
restore fails, its path is printed and the backup is kept:

```sh
BACKUP_DIR="/path/printed-for-the-backup"
PLIST="$HOME/Library/LaunchAgents/com.empireshq.tara.launchagent.plist"
if [ -n "$BACKUP_DIR" ] && [ -d "$BACKUP_DIR" ]; then
    restore_ok=1
    if [ ! -f "$BACKUP_DIR/ready" ]; then
        echo "Backup is not ready; kept at $BACKUP_DIR" >&2
        restore_ok=0
    fi
    plist_state=""
    if [ "$restore_ok" -eq 1 ]; then
        if [ -f "$BACKUP_DIR/launchagent.plist" ] && [ ! -f "$BACKUP_DIR/no-launchagent" ]; then
            plist_state="present"
        elif [ -f "$BACKUP_DIR/no-launchagent" ] && [ ! -f "$BACKUP_DIR/launchagent.plist" ]; then
            plist_state="absent"
        else
            echo "Backup has no valid launch agent state." >&2
            restore_ok=0
        fi
    fi
    flag_state=""
    if [ "$restore_ok" -eq 1 ]; then
        if [ -f "$BACKUP_DIR/startAtLoginRegistered" ] && [ ! -f "$BACKUP_DIR/no-startAtLoginRegistered" ]; then
            if flag_value="$(cat "$BACKUP_DIR/startAtLoginRegistered")"; then
                case "$flag_value" in
                    1|true|TRUE|yes|YES) flag_state="true" ;;
                    0|false|FALSE|no|NO) flag_state="false" ;;
                    *) echo "Backup flag is invalid." >&2; restore_ok=0 ;;
                esac
            else
                echo "Could not read the saved start-at-login flag." >&2
                restore_ok=0
            fi
        elif [ -f "$BACKUP_DIR/no-startAtLoginRegistered" ] && [ ! -f "$BACKUP_DIR/startAtLoginRegistered" ]; then
            flag_state="absent"
        else
            echo "Backup has no valid start-at-login flag state." >&2
            restore_ok=0
        fi
    fi
    if [ "$restore_ok" -eq 1 ]; then
        if [ "$plist_state" = "present" ]; then
            cp "$BACKUP_DIR/launchagent.plist" "$PLIST" || restore_ok=0
        else
            rm -f "$PLIST" || restore_ok=0
        fi
    fi
    if [ "$restore_ok" -eq 1 ]; then
        if [ "$flag_state" = "true" ] || [ "$flag_state" = "false" ]; then
            defaults write com.empireshq.tara tara.startAtLoginRegistered -bool "$flag_state" || restore_ok=0
        elif defaults read com.empireshq.tara tara.startAtLoginRegistered >/dev/null 2>&1; then
            defaults delete com.empireshq.tara tara.startAtLoginRegistered || restore_ok=0
        else
            read_status=$?
            if [ "$read_status" -ne 1 ]; then
                echo "Could not read the start-at-login flag (exit $read_status)." >&2
                restore_ok=0
            fi
        fi
    fi
    if [ "$restore_ok" -eq 1 ]; then
        rm -rf "$BACKUP_DIR"
    else
        echo "Restore failed; backup kept at $BACKUP_DIR" >&2
    fi
else
    echo "Backup directory not found: $BACKUP_DIR" >&2
fi
```

Remove the notification permission in System Settings > Notifications > Tara if
you want that cleaned up too.

## Notes

Tara.app is ad-hoc signed and not notarized. The bundle id is
`com.empireshq.tara`, the LaunchAgent label is
`com.empireshq.tara.launchagent`, and the start-at-login flag is
`tara.startAtLoginRegistered` in the app's UserDefaults domain. Only one copy
runs at a time, guarded by `~/Library/Application Support/Tara/instance.lock`.
