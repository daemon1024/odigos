package com.example.headsampling;

import org.springframework.boot.autoconfigure.condition.ConditionalOnProperty;
import org.springframework.web.bind.annotation.GetMapping;
import org.springframework.web.bind.annotation.PathVariable;
import org.springframework.web.bind.annotation.PostMapping;
import org.springframework.web.bind.annotation.RestController;

import java.util.LinkedHashMap;
import java.util.Map;

/**
 * HTTP route-matching paths. The /http-match routes are called by the e2e traffic job, and the
 * /http-match-peer routes, with the same shapes, by the periodic outbound client
 * ({@link HttpMatchPeriodicOutbound}). Keeping them apart lets tests count the server spans of
 * each without the other's requests.
 */
@RestController
@ConditionalOnProperty(name = "http.match.enable-routes", havingValue = "true", matchIfMissing = true)
public class HttpMatchController {

    @GetMapping("/http-match/control/no-rule")
    public Map<String, Object> httpMatchControl() {
        return route("control", "/http-match/control/no-rule",
                "no sampling rule targets this path; traces follow default pipeline behavior");
    }

    @GetMapping("/http-match/exact/target")
    public Map<String, Object> httpMatchExactTarget() {
        return route("exact_route", "/http-match/exact/target", "exact HTTP route match (full literal path)");
    }

    @PostMapping("/http-match/exact/post-target")
    public Map<String, Object> httpMatchExactPost() {
        return route("exact_route_post", "/http-match/exact/post-target", "POST-only exact path for client outbound tests");
    }

    @GetMapping("/http-match/prefix/segment")
    public Map<String, Object> httpMatchPrefixSegment() {
        return route("prefix_route", "/http-match/prefix/segment",
                "prefix HTTP route match (first segment after /http-match/prefix)");
    }

    @GetMapping("/http-match/prefix/segment/nested")
    public Map<String, Object> httpMatchPrefixNested() {
        return route("prefix_route", "/http-match/prefix/segment/nested",
                "prefix HTTP route match (deeper path under the same static prefix)");
    }

    @GetMapping("/http-match/texact/{resourceId}")
    public Map<String, Object> httpMatchTexact(@PathVariable String resourceId) {
        Map<String, Object> m = route("templatized_exact", "/http-match/texact/:resourceId",
                "templatized exact route (one dynamic segment)");
        m.put("resource_id", resourceId);
        return m;
    }

    @GetMapping("/http-match/tprefix/{tenantId}/items")
    public Map<String, Object> httpMatchTprefixItems(@PathVariable String tenantId) {
        Map<String, Object> m = route("templatized_prefix", "/http-match/tprefix/:tenantId/items",
                "templatized prefix (tenant/items)");
        m.put("tenant_id", tenantId);
        return m;
    }

    @GetMapping("/http-match/tprefix/{tenantId}/items/{itemId}")
    public Map<String, Object> httpMatchTprefixItem(@PathVariable String tenantId, @PathVariable String itemId) {
        Map<String, Object> m = route("templatized_prefix", "/http-match/tprefix/:tenantId/items/:itemId",
                "templatized prefix with extra path under items");
        m.put("tenant_id", tenantId);
        m.put("item_id", itemId);
        return m;
    }

    // Routes called by the periodic outbound client.

    @GetMapping("/http-match-peer/exact/target")
    public Map<String, Object> peerExactTarget() {
        return route("peer_exact_route", "/http-match-peer/exact/target", "exact route called by the periodic outbound client");
    }

    @PostMapping("/http-match-peer/exact/post-target")
    public Map<String, Object> peerExactPost() {
        return route("peer_exact_route_post", "/http-match-peer/exact/post-target",
                "POST exact route called by the periodic outbound client");
    }

    @GetMapping("/http-match-peer/prefix/segment")
    public Map<String, Object> peerPrefixSegment() {
        return route("peer_prefix_route", "/http-match-peer/prefix/segment", "prefix route called by the periodic outbound client");
    }

    @GetMapping("/http-match-peer/prefix/segment/nested")
    public Map<String, Object> peerPrefixNested() {
        return route("peer_prefix_route", "/http-match-peer/prefix/segment/nested",
                "nested prefix route called by the periodic outbound client");
    }

    @GetMapping("/http-match-peer/texact/{resourceId}")
    public Map<String, Object> peerTexact(@PathVariable String resourceId) {
        Map<String, Object> m = route("peer_templatized_exact", "/http-match-peer/texact/:resourceId",
                "templatized exact route called by the periodic outbound client");
        m.put("resource_id", resourceId);
        return m;
    }

    @GetMapping("/http-match-peer/tprefix/{tenantId}/items")
    public Map<String, Object> peerTprefixItems(@PathVariable String tenantId) {
        Map<String, Object> m = route("peer_templatized_prefix", "/http-match-peer/tprefix/:tenantId/items",
                "templatized prefix route called by the periodic outbound client");
        m.put("tenant_id", tenantId);
        return m;
    }

    @GetMapping("/http-match-peer/tprefix/{tenantId}/items/{itemId}")
    public Map<String, Object> peerTprefixItem(@PathVariable String tenantId, @PathVariable String itemId) {
        Map<String, Object> m = route("peer_templatized_prefix", "/http-match-peer/tprefix/:tenantId/items/:itemId",
                "templatized prefix route with extra path, called by the periodic outbound client");
        m.put("tenant_id", tenantId);
        m.put("item_id", itemId);
        return m;
    }

    private static Map<String, Object> route(String category, String endpoint, String description) {
        Map<String, Object> m = new LinkedHashMap<>();
        m.put("category", category);
        m.put("endpoint", endpoint);
        m.put("description", description);
        return m;
    }
}
