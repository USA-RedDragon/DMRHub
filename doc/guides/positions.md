# Share the position of your radio

DMRHub can track where your radio is, show it on a map, share it with the other users of the network, and send it to APRS-IS. Your radio must have GPS. DMRHub gets the position from location reports to the location server plugin, and from the GPS that the radio sends in a voice call when the hotspot or repeater passes it on. See [Where positions come from](../positions.md#where-positions-come-from).

For the facts behind each setting, see the [Positions reference](../positions.md).

## Step 1: Set up the radio

1. In the radio programming software, turn on GPS.
2. Set the radio to send its ARS registration and its location reports to one of the location server IDs, usually 5050 to 5059. Ask your admin for the IDs of your network. All ten IDs work the same way. The ID only picks the default APRS symbol (see the [table of symbols](../positions.md#location-server-ids)).
3. Turn on ARS, so that the radio registers when it turns on.

DMRHub keeps a position only when it comes through a hotspot or repeater that you own, or a shared repeater that an admin trusts. Positions through the hotspots of other users are dropped.

If the radio sends its GPS in voice calls instead, steps 2 and 3 are not necessary. DMRHub then gets a position each time you talk through a hotspot or repeater that passes the GPS on.

## Step 2: Turn on position tracking

Position tracking is off for each radio until you turn it on.

1. Log in and go to **Positions** (`<siteurl>/positions`).
2. Find the radio ID in the **Radios** list and click **Settings**.
3. Turn on **Position tracking**.
4. Pick **Report every** (how often the radio reports) and **Keep positions for** (how long DMRHub keeps them).
5. Click **Save**.

![The page of radio 3000001 with its position settings](../Screenshots/radio-positions-settings.png)

The next time the radio registers or DMRHub hears it, the location server asks the radio to report at that interval.

The list has your account ID and the radio IDs that you added on the Settings page. To add a radio, see [Add your other radio IDs](text-messages.md#add-your-other-radio-ids).

## Step 3: See the map

On the **Positions** page, the map shows where each radio last reported from, and its track. Pick **24 hours**, **7 days** or **30 days** to see a longer track. Click a radio, on the map or in the list, to see its last position, its accuracy, and the repeater and timeslot it came through.

![The Positions page with two radios and their tracks](../Screenshots/positions-map.png)

## Share your positions with other users

Only you see the positions of your radios, until you share them.

1. Go to **Positions**.
2. Turn on **Share my positions**.

Every logged-in user then sees your radios on their map. You see the radios of other users who share theirs, whether or not you share yours.

## Send your positions to APRS-IS

When the network has an APRS-IS login, you can send the positions of a tracked radio to APRS-IS. Sites such as aprs.fi then show them. Anyone can see positions on APRS-IS.

1. Open the settings page of the radio (**Positions**, then **Settings** next to the radio).
2. In the **APRS-IS** card, turn on **Send to APRS-IS**.
3. Pick the **SSID**, the **Symbol** and an optional **Comment**.
4. Click **Save**.

Your callsign must be a licensed amateur callsign.

## Download a track

On the settings page of a radio, use **Download the track** to save its positions as GPX, GeoJSON or CSV.

## Manage the LRRP subscription

With tracking on, the **LRRP subscription** card on the page of the radio shows whether the radio accepted the periodic location request, and when DMRHub last heard a report from it. The states are:

| State | Meaning |
| --- | --- |
| Configured | Tracking is on and no request was sent yet. |
| Pending | The request was sent and the radio has not answered. |
| Accepted | The radio runs the request and has sent no report yet. A radio without a GPS fix is also accepted, with the reason shown, and reports once it has a fix. |
| Reporting | Reports come. |
| Stale | No report or answer for three intervals. |
| Stopping, Stopped | A stop was sent, and the radio acknowledged it. |
| Stop failed | The stop was refused or not answered; the radio may still report, and DMRHub stops it again when it reports. |
| Failed | The radio refused the request or did not answer in a minute. |

The card sends three commands: send or resend the subscription, request one position, and unsubscribe. A radio answers a request that it already runs with a duplicate result, which DMRHub takes as accepted. A radio takes one command at a time, and the next one waits 30 seconds after the last one ended. You can cancel a command that has not ended. A user can send ten commands a minute. The commands need the Locator plugin to run and the radio to have been heard in the last two minutes. Turning tracking off, or removing the radio ID from your account, deletes the stored state.

## Turn off tracking

On the settings page of the radio, turn off **Position tracking** and click **Save**. DMRHub tells the radio to stop reporting and deletes the positions it kept for that radio.
