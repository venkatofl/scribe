package com.example.billing;

import java.util.List;
import java.util.UUID;
import org.springframework.http.HttpStatus;
import org.springframework.http.ResponseEntity;
import org.springframework.web.bind.annotation.*;

record Subscription(UUID id, String plan, Integer seats, java.time.Instant renewsAt) {}

record CreateSubscriptionRequest(String plan, Integer seats) {}

@RestController
@RequestMapping("/api/subscriptions")
public class SubscriptionController {

    @GetMapping
    public List<Subscription> list(@RequestParam(value = "plan", required = false) String plan,
                                   @RequestParam(defaultValue = "25") Integer limit) {
        return List.of();
    }

    @GetMapping("/{subscriptionId}")
    public ResponseEntity<Subscription> get(@PathVariable("subscriptionId") UUID subscriptionId) {
        return null;
    }

    @PostMapping
    @ResponseStatus(HttpStatus.CREATED)
    public Subscription create(@RequestBody CreateSubscriptionRequest request) {
        return null;
    }

    @DeleteMapping("/{subscriptionId}")
    @ResponseStatus(HttpStatus.NO_CONTENT)
    public void cancel(@PathVariable UUID subscriptionId,
                       @RequestHeader("X-Reason") String reason) {
    }
}
