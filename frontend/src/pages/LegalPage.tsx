import type { ReactNode } from 'react'
import { Link } from 'react-router'
import { Logo } from '../components/Logo'
import { SiteFooter } from '../components/SiteFooter'

function Page({ title, children }: { title: string; children: ReactNode }) {
  return (
    <div className="flex min-h-screen flex-col">
      <article className="mx-auto w-full max-w-2xl flex-1 px-5 py-16 text-[15px] leading-relaxed text-ink-300">
        <Link to="/" aria-label="Home" className="text-[20px] text-ink-100">
          <Logo />
        </Link>
        <h1 className="mt-10 text-[32px] leading-none font-semibold tracking-[-0.04em] text-ink-100">{title}</h1>
        <p className="mt-3 text-[13px] text-ink-600">16 December 2026</p>
        <div className="mt-8 space-y-4">{children}</div>
      </article>
      <SiteFooter />
    </div>
  )
}

function Section({ title, children }: { title: string; children: ReactNode }) {
  return (
    <section>
      <h2 className="text-[20px] font-semibold tracking-tight text-ink-100">{title}</h2>
      <div className="mt-2 space-y-3">{children}</div>
    </section>
  )
}

export function PrivacyPage() {
  return (
    <Page title="Privacy">
      <p>
        Petty (pettyy.uk) is a private photo and video library. The operator of pettyy.uk is the data controller. This page describes what the app collects, what it uses it for, and how to delete it. You can read it without an account. Write to privacy@pettyy.uk for a copy of your data or for deletion.
      </p>
      <Section title="Account data">
        <p>
          If you register, Petty receives your email address and name from the login service (Keycloak). Your password is stored only as a hash in Keycloak's database. Petty stores the Keycloak subject id so your library and connected clouds stay attached to you. A session cookie on pettyy.uk lasts 30 days unless you log out. The cookie is HttpOnly, so page scripts cannot read it.
        </p>
      </Section>
      <Section title="Google user data">
        <p>
          If you connect Google Drive, Petty requests the scope https://www.googleapis.com/auth/drive (full access to the files in your Drive). Google shows that permission because it is the scope that lets Petty see files you add yourself.
        </p>
        <p>
          Petty uses that access only to provide the library. It creates a folder named Petty at the root of My Drive, lists the photos and videos in that folder, downloads them to make thumbnails, and uploads files you add in Petty into that folder. Opening an item streams the original through the server. The stream is not saved. Petty does not read, modify, or delete files outside that folder.
        </p>
        <p>
          From Drive, Petty stores the file name, type, size, date, a content hash, and Google's file id, plus the thumbnail and preview images on its server. The original remains in your Drive. The refresh token that keeps the connection is encrypted on the server. It is not shown in the app and is not sent to anyone except Google, when Petty refreshes access.
        </p>
        <p>
          Google user data is used only to operate this library for you. It is not sold, not used for advertising, not used to train models, and not shared with another Petty user. Petty does not transfer it to others except the processors named below, and only so they can host or deliver the service.
        </p>
      </Section>
      <Section title="Other clouds">
        <p>
          Dropbox access is limited to the app folder Dropbox creates. OneDrive is asked for Files.ReadWrite on the whole drive, and Box for read and write on the whole account, because those are the permissions that work. In each case Petty only creates and reads a folder named Petty. The same metadata, thumbnails, and encrypted refresh token are stored as for Drive.
        </p>
      </Section>
      <Section title="Who else receives data">
        <p>
          Mailgun receives your email address when Keycloak sends a verification or password-reset message. Cloudflare carries the HTTPS connection while the site is published through Cloudflare. Google, Microsoft, Dropbox, and Box receive the API calls required to read and write the Petty folder in the account you connected. No other party receives your files or Google user data.
        </p>
      </Section>
      <Section title="How long it is kept">
        <p>
          Library rows and thumbnails are kept until you delete the item, unlink the account, or ask for the account to be erased. Unlinking deletes that account's stored token. Deleting a photo in Petty removes that row and its thumbnails. The original in your cloud is removed only when you delete it there, or when Petty's delete action for that item runs. Deleting your login in Keycloak does not by itself delete the library. Email privacy@pettyy.uk and the rows, thumbnails, and tokens for that subject id will be deleted.
        </p>
        <p>
          You can revoke Drive access yourself at https://myaccount.google.com/permissions. After that, Petty can no longer read the folder and will ask you to reconnect.
        </p>
      </Section>
      <Section title="Your rights">
        <p>
          You can ask for access, correction, or deletion, and you can complain to the Information Commissioner's Office. The law that applies is England and Wales.
        </p>
      </Section>
    </Page>
  )
}

export function TermsPage() {
  return (
    <Page title="Terms">
      <p>
        Petty is a private library for your own photos and videos. You must own the files you upload or have the right to store them. Your Dropbox, Google, Microsoft, or Box account stays under that company's terms. Petty is not those companies.
      </p>
      <p>
        You can stop using Petty and disconnect a storage account at any time. The operator can suspend an account that abuses the server. The service is not for anyone under 16.
      </p>
      <p>
        The software is provided as it runs. The operator is not liable for a provider outage, a lost connection to a storage account, or a file that failed to upload, except where England and Wales law does not allow that limit.
      </p>
      <p>These terms are governed by the law of England and Wales. Questions go to privacy@pettyy.uk.</p>
    </Page>
  )
}
