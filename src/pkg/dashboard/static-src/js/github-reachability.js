    /* "GitHub unreachable, scans paused": the status payload's
       githubReachability object is present only while the hive cannot reach
       its GitHub host (or mint an installation token) for N consecutive
       governor ticks. It is a network/egress problem, so the banner says
       what will not help. Text is set with textContent only. */
    var GH_REACH_STATE = 'github_unreachable';
    var GH_REACH_TIME_FORMAT = { year: 'numeric', month: 'short', day: 'numeric', hour: 'numeric', minute: '2-digit' };

    function githubReachabilityOf(data) {
      var r = data && data.githubReachability;
      return r && r.state === GH_REACH_STATE ? r : null;
    }

    function githubReachabilitySince(r) {
      return formatDashboardDateTime(r.firstFailedAt, GH_REACH_TIME_FORMAT, String(r.firstFailedAt || ''));
    }

    /* Shown where the UI would otherwise say it is waiting for the first
       governor scan; '' when GitHub is reachable. */
    function githubReachabilityWaitReason(data) {
      var r = githubReachabilityOf(data || window._lastStatus);
      if (!r) return '';
      return 'GitHub (' + r.host + ') is unreachable from this hive since '
        + githubReachabilitySince(r) + ' \u2014 scans are paused (' + r.classification + ').';
    }

    function renderGitHubReachabilityBanner(data) {
      var banner = document.getElementById('gh-reach-banner');
      if (!banner) return;
      var r = githubReachabilityOf(data);
      if (!r) {
        banner.setAttribute('hidden', '');
        return;
      }
      var desc = document.getElementById('gh-reach-banner-desc');
      if (desc) {
        desc.textContent = 'GitHub (' + r.host + ') is unreachable from this hive since '
          + githubReachabilitySince(r) + ' \u2014 scans are paused. Last error: ' + r.classification
          + '. This is a network/egress problem, not a hive fault. Rescan and restart will not help.';
      }
      var detail = document.getElementById('gh-reach-banner-detail');
      if (detail) detail.textContent = r.lastError || '';
      banner.removeAttribute('hidden');
    }
