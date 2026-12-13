import { useDocTitle } from '../hooks/useDocTitle'

export default function Privacy() {
  useDocTitle('Privacy Policy')
  return (
    <section className="legal-page">
      <div className="section-inner" style={{ maxWidth: 720, padding: '8rem 2rem 4rem' }}>
        <img src="/logo.svg" alt="Groflo" style={{ height: 24, marginBottom: '1.5rem' }} />
        <h1>Privacy Policy</h1>
        <p className="legal-updated">Effective: December 13, 2026</p>

        <p>
          Groflo, Inc. ("Groflo," "we," "us," or "our") makes a shared shopping list app, with Penny, our AI assistant. This policy tells you what we collect, how we use it, and what you control. We wrote it in plain English and we mean it.
        </p>

        <h2>1. Account and the Rally ecosystem</h2>
        <p>
          Your Groflo account is part of the <strong>Rally ecosystem</strong>, a shared identity layer that lets one Rally login work across Groflo and other Rally apps. <strong>Your account is shared. Your shopping list is not.</strong> Other Rally apps cannot read your list, your dietary preferences, your household, or your messages with Penny.
        </p>
        <p>
          When you create a Groflo account we record your email and display name as provided by Rally sign-in.
        </p>

        <h2>2. Texting</h2>
        <p>
          Groflo does not send or receive text messages and does not collect phone numbers.
        </p>

        <h2>3. Information we collect</h2>
        <ul>
          <li><strong>Email and name</strong> — used to identify your account and to address you in the app.</li>
          <li><strong>Shopping list data</strong> — items you add by app or email, your edits, and your check-offs.</li>
          <li><strong>Household relationships</strong> — who you share lists with.</li>
          <li><strong>Brand preferences and dietary attributes</strong> — saved when you correct Penny or set them in Settings.</li>
          <li><strong>Receipts you upload</strong> — to verify swap rebates. We extract the line items and store the parsed data; the original image is deleted within 30 days.</li>
          <li><strong>Usage data</strong> — page views, feature usage, and error reports, used to keep Penny working.</li>
        </ul>

        <h2>4. Service providers</h2>
        <p>
          We share the minimum data needed with the providers who run the service. Each provider sees only the slice of data they need.
        </p>
        <ul>
          <li><strong>Anthropic</strong> — runs the AI that turns your messages into list items. Your messages are sent for processing. Anthropic does not train its models on your data.</li>
          <li><strong>Stripe</strong> — processes payments from brand partners. Stripe is also the payments backbone for the Rally ecosystem.</li>
          <li><strong>Railway</strong> — hosts the Groflo backend.</li>
          <li><strong>Clerk</strong> — runs Rally sign-in.</li>
          <li><strong>SendGrid</strong> — sends transactional emails (for example, invitations and receipts), and receives the emails you forward to Penny so she can add their items to your list.</li>
          <li><strong>Google and OpenAI</strong> — backup services that read your messages and receipt photos only when Anthropic is unavailable, to turn them into list items. Google also suggests addresses as you type one.</li>
          <li><strong>Photos</strong> — a photo you add (of a list, a recipe or a receipt) goes to Anthropic, or to Google or OpenAI as backup, to read the items in it. Receipt photos are also checked for signs of editing before a rebate is paid; a receipt that fails the check earns no rebate.</li>
          <li><strong>PostHog</strong> — product analytics: the names of events such as adding items, sharing a list, or accepting or declining a swap, with counts and how something was shared, tied to your Groflo account ID. PostHog also records the page address and browser type with each event. It never receives money amounts, brand names or deals, and it does not record page views or clicks on its own. Used to improve the app.</li>
          <li><strong>Sentry</strong> — error reports from the app, so we can fix crashes.</li>
        </ul>
        <p>We do not use Google Analytics or advertising trackers.</p>

        <h2>5. How we use your data</h2>
        <ul>
          <li>To verify your identity and keep your account secure.</li>
          <li>To organize your list, learn your brand preferences, and respect your dietary attributes.</li>
          <li>To pay you brand swap rebates you have earned.</li>
          <li>To improve Penny — but only with anonymized, aggregated data, never your individual list.</li>
        </ul>

        <h2>6. Brand partners and rebates</h2>
        <p>
          Groflo is free for shoppers because brands pay to suggest products on your list. Suggestions are always labeled. Brand partners <strong>never</strong> see your name, your email, your address, or your individual list. They see aggregated, anonymized statistics about how often their products are chosen across the whole Groflo population.
        </p>

        <h2>7. Data retention</h2>
        <p>
          We keep your account data while your account is active. You can delete individual list items at any time in the app.
        </p>
        <p>
          You can delete your account in the app: open Settings and tap Delete my account. You are signed out everywhere and taken out of your household right away, and rebates not yet paid to you are canceled. Within 30 days we delete your personal data. We keep only what brand billing and the law require, with your name and email removed: the records of swaps, rebates and payouts and, for each receipt that proved a purchase, its store, date and matching lines and a fingerprint of its photo, so it cannot be used twice. Deleting your Groflo account does not delete your Rally sign-in, which other Rally apps use.
        </p>

        <h2>8. Security</h2>
        <p>
          We protect your data with encrypted connections (TLS), HttpOnly session cookies, and industry-standard server hardening. We do not store payment card numbers; Stripe does.
        </p>

        <h2>9. Your rights</h2>
        <p>
          You have the right to access, correct, export, or delete your personal data at any time. To get a copy of your data, open Settings and tap Download my data. We prepare a file with your profile and settings, your list and its history, saved lists, shopping trips, swaps, rebates, payouts, redeemed points, receipt details, what Penny has learned about you and the feedback you sent. The download link works for 24 hours. To delete your account, open Settings and tap Delete my account. California residents have additional rights under the CCPA, including the right not to be discriminated against for exercising those rights. We do not sell or share personal information as those terms are defined under the CCPA. To exercise any other right, or if you cannot sign in, email <a href="mailto:privacy@groflo.io">privacy@groflo.io</a>.
        </p>

        <h2>10. Children</h2>
        <p>
          Groflo is not for children under 13 and we do not knowingly collect data from children under 13.
        </p>

        <h2>11. Changes</h2>
        <p>
          When we make material changes to this policy we will notify you by email or by an in-app notice before the changes take effect. The "Effective" date at the top of this page always reflects the current version.
        </p>

        <h2>12. Contact</h2>
        <p>
          Questions or requests: <a href="mailto:privacy@groflo.io">privacy@groflo.io</a>.
        </p>
      </div>
    </section>
  )
}
