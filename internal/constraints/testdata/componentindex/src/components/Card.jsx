export default function Card({ title, children, footer: Footer }) {
  return (
    <section>
      <h2>{title}</h2>
      {children}
      {Footer && <Footer />}
    </section>
  );
}
