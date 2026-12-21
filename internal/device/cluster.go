// Derived from Aragonite Alexandria Server internal/boox/config.go, Apache-2.0.
package device

import (
	"net/url"
	"strings"

	"github.com/depau/floox/internal/journal"
)

// ClusterConfig carries the hosts tablets are pointed at.
type ClusterConfig struct {
	PublicURL   string
	OnyxBaseURL string
}

func (c ClusterConfig) validate() error {
	u, err := url.Parse(c.PublicURL)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") || (u.Scheme != "http" && u.Scheme != "https") {
		return errInvalidPublicURL
	}
	return nil
}

// Bucket is the OSS bucket name tablets see for this user's library.
func Bucket(uid string) string { return "ps-" + uid }

// stockHosts stay on Onyx for firmware, device configuration and unused logs.
// Store traffic goes to Floox.
var stockHosts = map[string]string{
	"onyxCloudDataHostBaseUrl": "https://en-data.boox.com",
	"onyxLogHostBaseUrl":       "https://en-lon.boox.com",
}

// Cluster is the native cluster definition PowerSync installs. Enrollment
// carries it, and enrolled devices fetch it again to update their endpoints.
func (s *Service) Cluster(uid string) map[string]any {
	base := strings.TrimRight(s.ClusterConfig.PublicURL, "/")
	ws := "ws" + strings.TrimPrefix(base, "http") + "/boox-neocloud"
	h := map[string]string{}
	for _, k := range []string{"onyxHostBaseUrl", "onyxContentHostBaseUrl", "onyxSend2BooxHostBaseUrl"} {
		h[k] = base
	}
	for k, v := range stockHosts {
		h[k] = v
	}
	h["shopBookUrl"] = base
	h["onyxMaterialHostBaseUrl"] = base + "/api/v1/boox/template-hub"
	h["onyxCouchbaseWSSHost"] = ws
	h["onyxMessageReplicator"] = ws
	o := map[string]string{}
	for _, k := range []string{"ossNoteEndPoint", "ossDeprecatedEndPoint", "ossAIEndPoint", "ossLogEndpoint", "ossTestEndpoint"} {
		o[k] = base
	}
	bucket := Bucket(uid)
	for _, k := range []string{"ossNoteBucket", "ossDeprecatedBucket", "ossAIBucket", "ossLogBucket", "ossTestBucket"} {
		o[k] = bucket
	}
	cluster := journal.ClusterLang(uid)
	return map[string]any{
		"clusterId": cluster, "lang": cluster, "name": "Floox", "region": "self-hosted",
		"clusterHost": h, "ossConfig": o,
		"couchbase":        map[string]string{"onyxCouchbaseWSSHost": ws},
		"messageCouchbase": map[string]string{"onyxCouchbaseWSSHost": ws},
	}
}
