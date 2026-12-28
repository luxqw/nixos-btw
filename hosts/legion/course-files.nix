# New course files into ~/Notes/Study, once a day, no model. The script lives beside the notes: it stays silent
# unless a sign-in is needed (a notification with a button). Rollback: systemctl --user disable --now course-files.timer
{
  lib,
  pkgs,
  ...
}: {
  systemd.user.services.course-files = {
    Unit = {
      Description = "Fetch new course files";
      ConditionPathExists = "%h/Notes/Study/.materials/run.sh";
    };
    Service = {
      Type = "oneshot";
      Environment = "PATH=${lib.makeBinPath [pkgs.libnotify]}:/run/current-system/sw/bin";
      ExecStart = "${pkgs.runtimeShell} %h/Notes/Study/.materials/run.sh";
      # The first downloads and a sign-in waiting for the password both take long.
      TimeoutStartSec = "3h";
    };
  };
  systemd.user.timers.course-files = {
    Unit.Description = "Fetch new course files every day";
    Timer = {
      OnCalendar = "*-*-* 11:00";
      # A day the laptop was off is caught up at the next login.
      Persistent = true;
    };
    Install.WantedBy = ["timers.target"];
  };
}
