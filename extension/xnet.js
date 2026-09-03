// xnet.js — runs in the MAIN world at document_start on x.com and twitter.com.
// Intercepts window.fetch and XMLHttpRequest to capture GraphQL API responses
// before page code renders or paint-gates them.
(function () {
  if (window.__attendXNetInjected) return;
  window.__attendXNetInjected = true;

  try {
    const TARGET_GRAPHQL = "/i/api/graphql/";
    const FORWARD_RE = /TweetDetail|TweetResultByRestId|HomeTimeline|HomeLatestTimeline/;

    function extractUrl(input) {
      if (!input) return "";
      if (typeof input === "string") return input;
      if (typeof input.url === "string") return input.url;
      if (typeof input.href === "string") return input.href;
      try {
        return String(input);
      } catch (_) {
        return "";
      }
    }

    function matchesFilter(url) {
      if (!url || typeof url !== "string") return false;
      if (!url.includes(TARGET_GRAPHQL)) return false;
      return FORWARD_RE.test(url);
    }

    function notify(url, status, body) {
      try {
        window.postMessage(
          {
            __attend: "net.capture",
            url: String(url),
            status: Number(status) || 0,
            body: String(body),
          },
          "*"
        );
      } catch (_) {}
    }

    // Intercept window.fetch
    if (typeof window.fetch === "function") {
      const origFetch = window.fetch;
      window.fetch = function (...args) {
        let p;
        try {
          p = origFetch.apply(this, args);
        } catch (err) {
          throw err;
        }
        try {
          const reqUrl = extractUrl(args[0]);
          return p.then(function (resp) {
            try {
              const finalUrl = (resp && resp.url) || reqUrl;
              if (matchesFilter(finalUrl) || matchesFilter(reqUrl)) {
                if (resp && typeof resp.clone === "function") {
                  resp
                    .clone()
                    .text()
                    .then(function (body) {
                      notify(finalUrl, resp.status, body);
                    })
                    .catch(function () {});
                }
              }
            } catch (_) {}
            return resp;
          });
        } catch (_) {
          return p;
        }
      };
    }

    // Intercept XMLHttpRequest
    if (typeof window.XMLHttpRequest === "function") {
      const proto = XMLHttpRequest.prototype;
      const origOpen = proto.open;
      const origSend = proto.send;

      proto.open = function (method, url, ...rest) {
        try {
          this.__attend_url = extractUrl(url);
        } catch (_) {}
        return origOpen.apply(this, [method, url, ...rest]);
      };

      proto.send = function (...args) {
        try {
          const reqUrl = this.__attend_url;
          this.addEventListener("load", function () {
            try {
              const finalUrl = this.responseURL || reqUrl;
              if (matchesFilter(finalUrl) || matchesFilter(reqUrl)) {
                let body = "";
                if (this.responseType === "" || this.responseType === "text") {
                  body = this.responseText;
                } else if (this.responseType === "json") {
                  body =
                    typeof this.response === "string"
                      ? this.response
                      : JSON.stringify(this.response);
                }
                notify(finalUrl, this.status, body);
              }
            } catch (_) {}
          });
        } catch (_) {}
        return origSend.apply(this, args);
      };
    }
  } catch (_) {}
})();
